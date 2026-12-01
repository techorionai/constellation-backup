// Package config reads the config file and the environment settings of the
// CLI (decisions D5, D6, and D12).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// Duration is a time.Duration that the YAML file writes in the Go format.
type Duration time.Duration

// UnmarshalYAML reads a duration such as 5m.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("%q is not a duration", s)
	}
	*d = Duration(v)
	return nil
}

// Std returns the value as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// Server is the connection data of the PostgreSQL server.
type Server struct {
	Host                string   `yaml:"host"`
	Port                int      `yaml:"port"`
	User                string   `yaml:"user"`
	PasswordFile        string   `yaml:"passwordFile"`
	PasswordEnv         string   `yaml:"passwordEnv"`
	SSLMode             string   `yaml:"sslMode"`
	SSLRootCert         string   `yaml:"sslRootCert"`
	ConnectTimeout      Duration `yaml:"connectTimeout"`
	MaintenanceDatabase string   `yaml:"maintenanceDatabase"`
}

// Target is the place where the sets are stored.
type Target struct {
	Type string `yaml:"type"`
	// Path is the folder of the local target.
	Path string `yaml:"path"`
	// The fields below are for the S3 target (decision D6 of plan 002).
	Bucket              string `yaml:"bucket"`
	Prefix              string `yaml:"prefix"`
	Region              string `yaml:"region"`
	Endpoint            string `yaml:"endpoint"`
	UsePathStyle        bool   `yaml:"usePathStyle"`
	PartSize            string `yaml:"partSize"`
	AccessKeyIDFile     string `yaml:"accessKeyIdFile"`
	SecretAccessKeyFile string `yaml:"secretAccessKeyFile"`
}

// Encryption is the setting of the encryption (decisions D1 and D4 of plan
// 002).
type Encryption struct {
	Recipients       []string `yaml:"recipients"`
	RecipientsFile   string   `yaml:"recipientsFile"`
	IdentityFile     string   `yaml:"identityFile"`
	AllowUnencrypted bool     `yaml:"allowUnencrypted"`
}

// Enabled reports whether new sets are encrypted.
func (e Encryption) Enabled() bool { return len(e.Recipients) > 0 || e.RecipientsFile != "" }

// Schedule is the setting of the command schedule (decision D9 of plan 002).
type Schedule struct {
	Cron        string   `yaml:"cron"`
	StopTimeout Duration `yaml:"stopTimeout"`
}

// Retention is the number of kept sets.
type Retention struct {
	Keep int `yaml:"keep"`
}

// Config is the config file.
type Config struct {
	Server          Server     `yaml:"server"`
	Databases       []string   `yaml:"databases"`
	Discover        bool       `yaml:"discover"`
	Exclude         []string   `yaml:"exclude"`
	LockWaitTimeout Duration   `yaml:"lockWaitTimeout"`
	Target          Target     `yaml:"target"`
	Retention       Retention  `yaml:"retention"`
	Encryption      Encryption `yaml:"encryption"`
	Schedule        Schedule   `yaml:"schedule"`
}

var (
	envRef      = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)
	passwordRef = regexp.MustCompile(`^\s*(passwordFile|passwordEnv)\s*:.*\$\{`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Expand replaces ${NAME} and ${NAME:-default} with the value of the
// environment variable (decision D5). A line that sets passwordFile or
// passwordEnv must not have a ${...} form.
func Expand(text string, lookup func(string) (string, bool)) (string, error) {
	lines := strings.Split(text, "\n")
	var errs []error
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if passwordRef.MatchString(line) {
			errs = append(errs, fmt.Errorf("line %d: a password field does not allow a ${...} form", i+1))
			continue
		}
		lines[i] = envRef.ReplaceAllStringFunc(line, func(m string) string {
			sub := envRef.FindStringSubmatch(m)
			if v, ok := lookup(sub[1]); ok && v != "" {
				return v
			}
			if strings.Contains(m, ":-") {
				return sub[2]
			}
			errs = append(errs, fmt.Errorf("line %d: the environment variable %s is not set", i+1, sub[1]))
			return m
		})
	}
	return strings.Join(lines, "\n"), errors.Join(errs...)
}

// Parse reads and checks a config file.
func Parse(text string, lookup func(string) (string, bool)) (*Config, error) {
	text, err := Expand(text, lookup)
	if err != nil {
		return nil, err
	}
	cfg := Config{
		Server: Server{
			Port: 5432, SSLMode: "disable", MaintenanceDatabase: "postgres",
			ConnectTimeout: Duration(10 * time.Second),
		},
		LockWaitTimeout: Duration(5 * time.Minute),
		Retention:       Retention{Keep: 7},
		Target:          Target{Type: "local", PartSize: "16MiB", Region: "us-east-1"},
		Schedule:        Schedule{Cron: "0 2 * * *", StopTimeout: Duration(30 * time.Minute)},
	}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(text)))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Load reads the config file at path.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // The operator sets the path.
	if err != nil {
		return nil, fmt.Errorf("read the config: %w", err)
	}
	return Parse(string(b), os.LookupEnv)
}

// Validate checks all rules of the config.
func (c *Config) Validate() error {
	var errs []error
	bad := func(field, msg string) { errs = append(errs, fmt.Errorf("%s: %s", field, msg)) }

	s := c.Server
	if s.Host == "" {
		bad("server.host", "is required")
	}
	if s.Port < 1 || s.Port > 65535 {
		bad("server.port", "must be 1 to 65535")
	}
	if s.User == "" {
		bad("server.user", "is required")
	}
	if s.PasswordFile != "" && s.PasswordEnv != "" {
		bad("server.passwordFile", "and server.passwordEnv cannot both have a value")
	}
	switch s.SSLMode {
	case "disable", "require":
	case "verify-ca", "verify-full":
		switch {
		case s.SSLRootCert == "":
			bad("server.sslRootCert", "is required for sslMode "+s.SSLMode)
		case !filepath.IsAbs(s.SSLRootCert):
			bad("server.sslRootCert", "must be an absolute path")
		default:
			if st, err := os.Stat(s.SSLRootCert); err != nil || st.IsDir() {
				bad("server.sslRootCert", "must be a file that exists")
			}
		}
	default:
		bad("server.sslMode", "must be disable, require, verify-ca, or verify-full")
	}
	if d := s.ConnectTimeout.Std(); d < 2*time.Second || d > 300*time.Second || d%time.Second != 0 {
		bad("server.connectTimeout", "must be 2s to 300s in whole seconds")
	}
	if !domain.ValidName(s.MaintenanceDatabase) {
		bad("server.maintenanceDatabase", "is not a valid database name")
	}
	if d := c.LockWaitTimeout.Std(); d < time.Second || d > 24*time.Hour {
		bad("lockWaitTimeout", "must be 1s to 24h")
	}
	if !c.Discover && len(c.Databases) == 0 {
		bad("databases", "needs one or more names when discover is false")
	}
	for _, n := range append(append([]string{}, c.Databases...), c.Exclude...) {
		if !domain.ValidName(n) {
			bad("databases", fmt.Sprintf("name %q is not valid", n))
		}
	}
	errs = append(errs, c.validateTarget()...)
	errs = append(errs, c.validateEncryption()...)
	if _, err := ParseCron(c.Schedule.Cron); err != nil {
		bad("schedule.cron", err.Error())
	}
	if d := c.Schedule.StopTimeout.Std(); d < time.Second || d > 24*time.Hour {
		bad("schedule.stopTimeout", "must be 1s to 24h")
	}
	if c.Retention.Keep < 1 || c.Retention.Keep > 1000 {
		bad("retention.keep", "must be 1 to 1000")
	}
	return errors.Join(errs...)
}

var (
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	partSize   = regexp.MustCompile(`^([0-9]{1,4})MiB$`)
)

// Limits of partSize in MiB.
const (
	minPartMiB = 5
	maxPartMiB = 512
)

// PartSizeBytes returns the part size of the S3 upload in bytes.
func (t Target) PartSizeBytes() int64 {
	m := partSize.FindStringSubmatch(t.PartSize)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return int64(n) << 20
}

// ValidPrefix reports whether prefix is a valid S3 key prefix (decision D6 of
// plan 002). An empty prefix is valid.
func ValidPrefix(prefix string) bool {
	return !strings.HasPrefix(prefix, "/") && !strings.HasSuffix(prefix, "/") &&
		!strings.Contains(prefix, `\`) && !strings.Contains(prefix, "..") &&
		!strings.Contains(prefix, "//")
}

func (c *Config) validateTarget() []error {
	var errs []error
	bad := func(field, msg string) { errs = append(errs, fmt.Errorf("%s: %s", field, msg)) }
	t := c.Target
	switch t.Type {
	case "local":
		if !filepath.IsAbs(t.Path) && !strings.HasPrefix(t.Path, "/") {
			bad("target.path", "must be an absolute path")
		}
	case "s3":
		if !bucketName.MatchString(t.Bucket) {
			bad("target.bucket", "is required and must be a valid bucket name")
		}
		if !ValidPrefix(t.Prefix) {
			bad("target.prefix", "must have no leading or trailing /, no backslash, and no ..")
		}
		if t.Region == "" {
			bad("target.region", "is required")
		}
		if t.Endpoint != "" {
			u, err := url.Parse(t.Endpoint)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				bad("target.endpoint", "must be an http or https URL")
			}
		}
		if m := partSize.FindStringSubmatch(t.PartSize); m == nil {
			bad("target.partSize", "must be an integer with the unit MiB, for example 16MiB")
		} else if n, _ := strconv.Atoi(m[1]); n < minPartMiB || n > maxPartMiB {
			bad("target.partSize", "must be 5MiB to 512MiB")
		}
		if (t.AccessKeyIDFile == "") != (t.SecretAccessKeyFile == "") {
			bad("target.accessKeyIdFile", "and target.secretAccessKeyFile must both have a value or both be empty")
		}
	default:
		bad("target.type", "must be local or s3")
	}
	return errs
}

func (c *Config) validateEncryption() []error {
	var errs []error
	bad := func(field, msg string) { errs = append(errs, fmt.Errorf("%s: %s", field, msg)) }
	e := c.Encryption
	if len(e.Recipients) > 0 && e.RecipientsFile != "" {
		bad("encryption.recipients", "and encryption.recipientsFile cannot both have a value")
	}
	for i, r := range e.Recipients {
		if _, err := age.ParseX25519Recipient(strings.TrimSpace(r)); err != nil {
			bad(fmt.Sprintf("encryption.recipients[%d]", i), "is not an age public key")
		}
	}
	return errs
}

// cronFields is the parser of schedule.cron. It reads 5 fields and no
// descriptor.
var cronFields = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ParseCron reads a cron expression of 5 fields. The time zone is UTC.
func ParseCron(spec string) (cron.Schedule, error) {
	if len(strings.Fields(spec)) != 5 {
		return nil, errors.New("must have 5 fields: minute, hour, day of month, month, day of week")
	}
	s, err := cronFields.Parse("CRON_TZ=UTC " + spec)
	if err != nil {
		return nil, fmt.Errorf("is not a valid cron expression: %w", err)
	}
	return s, nil
}

// Password returns the password of the server. It reads passwordFile or the
// variable that passwordEnv names. The error never has a password value.
func (s Server) Password(lookup func(string) (string, bool)) (string, error) {
	return ReadPassword(s.PasswordFile, s.PasswordEnv, lookup)
}

// ReadPassword reads a password from a file or from an environment variable.
func ReadPassword(file, env string, lookup func(string) (string, bool)) (string, error) {
	switch {
	case file != "":
		b, err := os.ReadFile(file) //nolint:gosec // The operator sets the path.
		if err != nil {
			return "", fmt.Errorf("read the password file: %w", err)
		}
		return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), nil
	case env != "":
		if !envName.MatchString(env) {
			return "", errors.New("passwordEnv is not a valid variable name")
		}
		v, ok := lookup(env)
		if !ok || v == "" {
			return "", fmt.Errorf("the environment variable %s is not set", env)
		}
		return v, nil
	}
	return "", nil
}
