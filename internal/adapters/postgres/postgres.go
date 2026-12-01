// Package postgres is the catalog adapter. It reads and changes the databases
// of a PostgreSQL server with pgx.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/catalog"
)

// lockKey is the key of the advisory lock (decision D13).
const lockKey int64 = 7_040_181_001

// Conn is the connection data of the server.
type Conn struct {
	Host           string
	Port           int
	User           string
	Password       string
	SSLMode        string
	SSLRootCert    string
	ConnectTimeout time.Duration
	Maintenance    string
}

// Catalog is the adapter.
type Catalog struct {
	c Conn

	mu   sync.Mutex
	conn *pgx.Conn
}

var _ catalog.Catalog = (*Catalog)(nil)

// New makes a catalog. It connects when the first call needs a connection.
func New(c Conn) *Catalog { return &Catalog{c: c} }

func (c *Catalog) url() string {
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.c.User, c.c.Password),
		Host:   net.JoinHostPort(c.c.Host, strconv.Itoa(c.c.Port)),
		Path:   "/" + c.c.Maintenance,
	}
	q := url.Values{}
	q.Set("sslmode", c.c.SSLMode)
	if c.c.SSLRootCert != "" {
		q.Set("sslrootcert", c.c.SSLRootCert)
	}
	q.Set("connect_timeout", strconv.Itoa(int(c.c.ConnectTimeout/time.Second)))
	q.Set("application_name", "constellation-backup")
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *Catalog) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, c.url())
	if err != nil {
		// The error of pgx has no password.
		return nil, fmt.Errorf("connect to the server: %w", err)
	}
	return conn, nil
}

func (c *Catalog) get(ctx context.Context) (*pgx.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil && !c.conn.IsClosed() {
		return c.conn, nil
	}
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	c.conn = conn
	return conn, nil
}

// Close closes the connection.
func (c *Catalog) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Close(context.Background())
		c.conn = nil
	}
}

// ident quotes an identifier.
func ident(s string) string { return pgx.Identifier{s}.Sanitize() }

// lit quotes a string literal.
func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (c *Catalog) exec(ctx context.Context, sql string) error {
	conn, err := c.get(ctx)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, sql)
	return err
}

// ServerVersionNum returns server_version_num.
func (c *Catalog) ServerVersionNum(ctx context.Context) (int, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return 0, err
	}
	var s string
	if err := conn.QueryRow(ctx, "SHOW server_version_num").Scan(&s); err != nil {
		return 0, err
	}
	return strconv.Atoi(s)
}

// ServerVersion returns server_version.
func (c *Catalog) ServerVersion(ctx context.Context) (string, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return "", err
	}
	var s string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&s); err != nil {
		return "", err
	}
	if f := strings.Fields(s); len(f) > 0 {
		return f[0], nil
	}
	return s, nil
}

// ListDatabases returns the databases that accept connections.
func (c *Catalog) ListDatabases(ctx context.Context) ([]string, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE datallowconn ORDER BY datname")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

type dbJSON struct {
	Collate     *string  `json:"datcollate"`
	Ctype       *string  `json:"datctype"`
	LocProvider string   `json:"datlocprovider"`
	Locale      *string  `json:"datlocale"`
	ICULocale   *string  `json:"daticulocale"`
	ACL         []string `json:"datacl"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Info returns the data of a database.
func (c *Catalog) Info(ctx context.Context, name string) (catalog.DBInfo, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return catalog.DBInfo{}, err
	}
	var (
		owner, enc string
		allow      bool
		raw        []byte
	)
	err = conn.QueryRow(ctx, `SELECT pg_get_userbyid(d.datdba), pg_encoding_to_char(d.encoding),
		d.datallowconn, to_jsonb(d) FROM pg_database d WHERE d.datname = $1`, name).Scan(&owner, &enc, &allow, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return catalog.DBInfo{}, domain.ErrNotFound
	}
	if err != nil {
		return catalog.DBInfo{}, err
	}
	var j dbJSON
	if err := json.Unmarshal(raw, &j); err != nil {
		return catalog.DBInfo{}, err
	}
	p := domain.Properties{Encoding: enc, Collation: str(j.Collate), Ctype: str(j.Ctype), ACL: j.ACL}
	switch j.LocProvider {
	case "i":
		p.LocaleProvider, p.Locale = "icu", str(j.Locale)
		if p.Locale == "" {
			p.Locale = str(j.ICULocale)
		}
	case "b":
		p.LocaleProvider, p.Locale = "builtin", str(j.Locale)
	default:
		p.LocaleProvider = "libc"
	}
	var settings []string
	err = conn.QueryRow(ctx, `SELECT s.setconfig FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = $1 AND s.setrole = 0`, name).Scan(&settings)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return catalog.DBInfo{}, err
	}
	p.Settings = settings
	return catalog.DBInfo{Name: name, Owner: owner, AllowConn: allow, Properties: p}, nil
}

// RoleExists reports whether a role exists.
func (c *Catalog) RoleExists(ctx context.Context, role string) (bool, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	err = conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&ok)
	return ok, err
}

// TryLock takes the advisory lock on its own connection.
func (c *Catalog) TryLock(ctx context.Context) (func(), bool, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, false, err
	}
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&ok); err != nil {
		_ = conn.Close(context.Background())
		return nil, false, err
	}
	if !ok {
		_ = conn.Close(context.Background())
		return nil, false, nil
	}
	return func() { _ = conn.Close(context.Background()) }, true, nil
}

// CreateDatabase makes an empty database from template0.
func (c *Catalog) CreateDatabase(ctx context.Context, name, owner string, p domain.Properties) error {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE DATABASE %s TEMPLATE template0 OWNER %s ENCODING %s", ident(name), ident(owner), lit(p.Encoding))
	switch p.LocaleProvider {
	case "icu":
		fmt.Fprintf(&b, " LOCALE_PROVIDER icu ICU_LOCALE %s", lit(p.Locale))
	case "builtin":
		fmt.Fprintf(&b, " LOCALE_PROVIDER builtin BUILTIN_LOCALE %s", lit(p.Locale))
	}
	if p.Collation != "" {
		fmt.Fprintf(&b, " LC_COLLATE %s", lit(p.Collation))
	}
	if p.Ctype != "" {
		fmt.Fprintf(&b, " LC_CTYPE %s", lit(p.Ctype))
	}
	return c.exec(ctx, b.String())
}

var (
	settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	listValue   = regexp.MustCompile(`^[A-Za-z0-9_, "$.-]+$`)
)

var privilegeNames = map[byte]string{'C': "CREATE", 'T': "TEMPORARY", 'c': "CONNECT"}

// ApplyProperties applies the ACL and the SET values.
func (c *Catalog) ApplyProperties(ctx context.Context, name, owner string, p domain.Properties) error {
	if len(p.ACL) > 0 {
		if err := c.exec(ctx, "REVOKE ALL ON DATABASE "+ident(name)+" FROM PUBLIC"); err != nil {
			return err
		}
	}
	for _, item := range p.ACL {
		grantee, privs, _, ok := domain.ParseACLItem(item)
		if !ok {
			return fmt.Errorf("the ACL item %q is not valid", item)
		}
		if grantee == owner {
			continue
		}
		who := "PUBLIC"
		if grantee != "" {
			who = ident(grantee)
		}
		var plain, option []string
		for i := 0; i < len(privs); i++ {
			word, known := privilegeNames[privs[i]]
			if !known {
				continue
			}
			if i+1 < len(privs) && privs[i+1] == '*' {
				option = append(option, word)
				i++
				continue
			}
			plain = append(plain, word)
		}
		if len(plain) > 0 {
			if err := c.exec(ctx, fmt.Sprintf("GRANT %s ON DATABASE %s TO %s", strings.Join(plain, ", "), ident(name), who)); err != nil {
				return err
			}
		}
		if len(option) > 0 {
			if err := c.exec(ctx, fmt.Sprintf("GRANT %s ON DATABASE %s TO %s WITH GRANT OPTION", strings.Join(option, ", "), ident(name), who)); err != nil {
				return err
			}
		}
	}
	for _, s := range p.Settings {
		key, val, ok := strings.Cut(s, "=")
		if !ok || !settingName.MatchString(key) {
			return fmt.Errorf("the database setting %q is not valid", s)
		}
		value := lit(val)
		if key == "search_path" && listValue.MatchString(val) {
			value = val
		}
		if err := c.exec(ctx, fmt.Sprintf("ALTER DATABASE %s SET %s TO %s", ident(name), key, value)); err != nil {
			return err
		}
	}
	return nil
}

// AllowConnections sets ALLOW_CONNECTIONS.
func (c *Catalog) AllowConnections(ctx context.Context, name string, allow bool) error {
	return c.exec(ctx, fmt.Sprintf("ALTER DATABASE %s ALLOW_CONNECTIONS %t", ident(name), allow))
}

// Sessions counts the other sessions of a database.
func (c *Catalog) Sessions(ctx context.Context, name string) (int, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return 0, err
	}
	var n int
	err = conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", name).Scan(&n)
	return n, err
}

// TerminateSessions ends the sessions of a database.
func (c *Catalog) TerminateSessions(ctx context.Context, name string) error {
	conn, err := c.get(ctx)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", name)
	return err
}

// Rename renames a database.
func (c *Catalog) Rename(ctx context.Context, from, to string) error {
	return c.exec(ctx, fmt.Sprintf("ALTER DATABASE %s RENAME TO %s", ident(from), ident(to)))
}

// Drop deletes a database if it exists.
func (c *Catalog) Drop(ctx context.Context, name string) error {
	return c.exec(ctx, "DROP DATABASE IF EXISTS "+ident(name)+" WITH (FORCE)")
}
