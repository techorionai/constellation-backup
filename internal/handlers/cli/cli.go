// Package cli is the primary adapter of the tool. It parses the command line,
// calls the use cases, prints the result, and maps errors to exit codes
// (decisions D12, D20, and D23).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/app/queries"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/handlers/scheduler"
)

// Creator runs a backup.
type Creator interface {
	Execute(ctx context.Context, req commands.CreateRequest) (commands.CreateResult, error)
}

// Restorer runs a restore.
type Restorer interface {
	Execute(ctx context.Context, req commands.RestoreRequest) (commands.RestoreResult, error)
}

// Pruner runs prune.
type Pruner interface {
	Execute(ctx context.Context) ([]domain.SetID, error)
}

// Lister lists the sets.
type Lister interface {
	Execute(ctx context.Context) ([]domain.Set, error)
}

// Checker checks the config.
type Checker interface {
	Execute(ctx context.Context) (queries.CheckResult, error)
}

// ScheduleApp is what the command schedule needs (decisions D9 to D11 of plan
// 002).
type ScheduleApp struct {
	// Schedule gives the times of the runs.
	Schedule scheduler.Schedule
	// StopTimeout is the time that the command waits for an active run after
	// SIGTERM.
	StopTimeout time.Duration
	// Skipped counts a skipped run. It can be nil.
	Skipped func(ctx context.Context, reason string)
	// Start starts the admin server and does the work of the start: the config
	// check and the value of last_success. The admin server is ready after
	// Start returns without an error. The returned function stops the admin
	// server.
	Start func(ctx context.Context) (stop func(context.Context), err error)
}

// App is a set of use cases for one run.
type App struct {
	Create   Creator
	Restore  Restorer
	Prune    Pruner
	List     Lister
	Check    Checker
	Schedule *ScheduleApp
	// Close releases the resources and flushes the telemetry.
	Close func(ctx context.Context)
}

// Options are the settings of the command line that change the build of the
// App.
type Options struct {
	ConfigPath   string
	User         string
	PasswordFile string
	PasswordEnv  string
	// IdentityFile is the age identity file of a restore.
	IdentityFile string
}

// Builder makes the App from the options.
type Builder func(ctx context.Context, o Options) (*App, error)

// Env is everything that Run needs from the process.
type Env struct {
	Stdout, Stderr io.Writer
	Version        string
	Build          Builder
	// DumpVersion returns the version line of pg_dump.
	DumpVersion func(ctx context.Context) (string, error)
	// Keygen makes a new age identity. It returns the identity text and the
	// recipient text.
	Keygen func() (identity, recipient string, err error)
	// AdminAddr returns the address of the admin server of the command
	// schedule, for example ":9090".
	AdminAddr func() string
}

// The exit codes.
const (
	ExitOK       = 0
	ExitError    = 1
	ExitUsage    = 2
	ExitFailed   = 3
	ExitLocked   = 4
	ExitSessions = 5
)

// ExitCode maps an error to an exit code.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, domain.ErrUsage):
		return ExitUsage
	case errors.Is(err, domain.ErrFailedDatabases):
		return ExitFailed
	case errors.Is(err, domain.ErrLocked):
		return ExitLocked
	case errors.Is(err, domain.ErrSessionsActive):
		return ExitSessions
	default:
		return ExitError
	}
}

const usage = `usage: constellation-backup <command> [flags]

commands:
  create --all | --database <name> ...
  restore [--set <id>] (--all | --database <name> ...) [--terminate-connections] [--drop-previous]
          [--user <role>] [--password-file <file> | --password-env <name>]
          [--identity-file <file>]
  list [--json]
  prune
  config check
  schedule [--run-now]
  healthcheck [--addr <host:port>]
  keygen --out <file>
  version

all commands except version, healthcheck, and keygen take --config <file>.
`

type names []string

func (n *names) String() string     { return strings.Join(*n, ",") }
func (n *names) Set(v string) error { *n = append(*n, v); return nil }

// Run runs one command and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if len(args) == 0 {
		return usageError(env, "no command")
	}
	cmd, rest := args[0], args[1:]
	if cmd == "config" {
		if len(rest) == 0 || rest[0] != "check" {
			return usageError(env, "unknown command: config "+strings.Join(rest, " "))
		}
		cmd, rest = "config check", rest[1:]
	}
	switch cmd {
	case "version":
		return version(ctx, env)
	case "create":
		return create(ctx, rest, env)
	case "restore":
		return restore(ctx, rest, env)
	case "list":
		return list(ctx, rest, env)
	case "prune":
		return prune(ctx, rest, env)
	case "config check":
		return check(ctx, rest, env)
	case "schedule":
		return schedule(ctx, rest, env)
	case "healthcheck":
		return healthcheck(ctx, rest, env)
	case "keygen":
		return keygen(rest, env)
	case "help", "-h", "--help":
		fprint(env.Stdout, usage)
		return ExitOK
	default:
		return usageError(env, "unknown command: "+cmd)
	}
}

func usageError(env Env, msg string) int {
	fprintf(env.Stderr, "error: %s\n%s", msg, usage)
	return ExitUsage
}

// flags makes a flag set that prints no output of its own.
func flags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	config := fs.String("config", "", "path of the config file")
	return fs, config
}

// parse parses the flags and rejects extra arguments.
func parse(env Env, fs *flag.FlagSet, args []string) (ok bool) {
	if err := fs.Parse(args); err != nil {
		usageError(env, err.Error())
		return false
	}
	if fs.NArg() > 0 {
		usageError(env, "unexpected argument: "+fs.Arg(0))
		return false
	}
	return true
}

func version(ctx context.Context, env Env) int {
	fprintf(env.Stdout, "constellation-backup %s\n", env.Version)
	if env.DumpVersion != nil {
		v, err := env.DumpVersion(ctx)
		if err != nil {
			v = "pg_dump is not available"
		}
		fprintln(env.Stdout, v)
	}
	return ExitOK
}

// open builds the App and prints a build error.
func open(ctx context.Context, env Env, o Options) (*App, int) {
	app, err := env.Build(ctx, o)
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
		return nil, ExitCode(err)
	}
	return app, ExitOK
}

func finish(ctx context.Context, env Env, app *App, err error) int {
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
	}
	if app.Close != nil {
		app.Close(context.WithoutCancel(ctx))
	}
	return ExitCode(err)
}

func create(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("create")
	all := fs.Bool("all", false, "back up all databases")
	var dbs names
	fs.Var(&dbs, "database", "back up one database (repeatable)")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	if *all == (len(dbs) > 0) {
		return usageError(env, "use --all or --database")
	}
	for _, d := range dbs {
		if !domain.ValidName(d) {
			return usageError(env, fmt.Sprintf("database name %q is not valid", d))
		}
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg})
	if app == nil {
		return code
	}
	res, err := app.Create.Execute(ctx, commands.CreateRequest{All: *all, Databases: dbs})
	printCreate(env, res)
	return finish(ctx, env, app, err)
}

func printCreate(env Env, res commands.CreateResult) {
	for _, d := range res.Manifest.Databases {
		if d.Status == domain.StatusOK {
			fprintf(env.Stdout, "ok      %s %d bytes\n", d.Name, d.Size)
		} else {
			fprintf(env.Stdout, "failed  %s %s\n", d.Name, d.Error)
		}
	}
	if res.Manifest.ID != "" {
		fprintf(env.Stdout, "set %s %s\n", res.Manifest.ID, res.Manifest.State())
	}
}

func restore(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("restore")
	set := fs.String("set", "", "set ID")
	all := fs.Bool("all", false, "restore all databases of the set")
	var dbs names
	fs.Var(&dbs, "database", "restore one database (repeatable)")
	terminate := fs.Bool("terminate-connections", false, "end the sessions of the databases")
	drop := fs.Bool("drop-previous", false, "delete the old databases after the swap")
	user := fs.String("user", "", "role for this run")
	pwFile := fs.String("password-file", "", "password file for this run")
	pwEnv := fs.String("password-env", "", "password variable for this run")
	identity := fs.String("identity-file", "", "age identity file for an encrypted set")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	if *all == (len(dbs) > 0) {
		return usageError(env, "use --all or --database")
	}
	if *identity != "" {
		if st, err := os.Stat(*identity); err != nil || st.IsDir() {
			return usageError(env, "--identity-file must be a file that exists")
		}
	}
	if *pwFile != "" && *pwEnv != "" {
		return usageError(env, "use --password-file or --password-env")
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg, User: *user, PasswordFile: *pwFile, PasswordEnv: *pwEnv, IdentityFile: *identity})
	if app == nil {
		return code
	}
	res, err := app.Restore.Execute(ctx, commands.RestoreRequest{
		Set: *set, All: *all, Databases: dbs, TerminateConnections: *terminate, DropPrevious: *drop,
	})
	if err == nil {
		fprintf(env.Stdout, "restored from set %s: %s\n", res.Set, strings.Join(res.Restored, ", "))
		for _, p := range res.Previous {
			fprintf(env.Stdout, "old database kept as %s\n", p)
		}
	}
	return finish(ctx, env, app, err)
}

func list(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("list")
	asJSON := fs.Bool("json", false, "print the manifests as JSON")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg})
	if app == nil {
		return code
	}
	sets, err := app.List.Execute(ctx)
	if err == nil {
		if *asJSON {
			err = printJSON(env.Stdout, sets)
		} else {
			printSets(env.Stdout, sets)
		}
	}
	return finish(ctx, env, app, err)
}

type jsonSet struct {
	ID       domain.SetID     `json:"id"`
	State    domain.SetState  `json:"state"`
	Manifest *domain.Manifest `json:"manifest,omitempty"`
}

func printJSON(w io.Writer, sets []domain.Set) error {
	out := make([]jsonSet, 0, len(sets))
	for _, s := range sets {
		out = append(out, jsonSet{ID: s.ID, State: s.State, Manifest: s.Manifest})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func printSets(w io.Writer, sets []domain.Set) {
	for _, s := range sets {
		var total int64
		var failed []string
		count := 0
		if s.Manifest != nil {
			count = len(s.Manifest.Databases)
			for _, d := range s.Manifest.Databases {
				total += d.Size
				if d.Status != domain.StatusOK {
					failed = append(failed, d.Name)
				}
			}
		}
		line := fmt.Sprintf("%s  %s  %d databases  %d bytes", s.ID, s.State, count, total)
		if len(failed) > 0 {
			line += "  failed: " + strings.Join(failed, ",")
		}
		fprintln(w, line)
	}
}

func prune(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("prune")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg})
	if app == nil {
		return code
	}
	deleted, err := app.Prune.Execute(ctx)
	for _, id := range deleted {
		fprintf(env.Stdout, "deleted %s\n", id)
	}
	return finish(ctx, env, app, err)
}

func check(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("config check")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg})
	if app == nil {
		return code
	}
	res, err := app.Check.Execute(ctx)
	if err == nil {
		fprintf(env.Stdout, "server %s, %s\n", res.ServerVersion, res.DumpVersion)
		fprintf(env.Stdout, "databases: %s\n", strings.Join(res.Databases, ", "))
		for _, n := range res.Invalid {
			fprintf(env.Stdout, "warning: database name %q is not valid and fails\n", n)
		}
		fprintf(env.Stdout, "target has %d sets\n", res.Sets)
		if res.Recipients > 0 {
			fprintf(env.Stdout, "encryption: %d recipients\n", res.Recipients)
		}
	}
	return finish(ctx, env, app, err)
}

// schedule runs create --all at the times of schedule.cron (decision D9 of plan
// 002). It runs until SIGTERM.
func schedule(ctx context.Context, args []string, env Env) int {
	fs, cfg := flags("schedule")
	runNow := fs.Bool("run-now", false, "run one backup at the start")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	app, code := open(ctx, env, Options{ConfigPath: *cfg})
	if app == nil {
		return code
	}
	if app.Schedule == nil {
		return finish(ctx, env, app, errors.New("the schedule is not set up"))
	}
	stop, err := app.Schedule.Start(ctx)
	if err != nil {
		return finish(ctx, env, app, err)
	}
	s := &scheduler.Scheduler{
		Schedule: app.Schedule.Schedule, LockedCode: ExitLocked, Skipped: app.Schedule.Skipped,
		StopTimeout: app.Schedule.StopTimeout, Logger: slog.Default(),
		Job: func(ctx context.Context) int {
			res, err := app.Create.Execute(ctx, commands.CreateRequest{All: true})
			printCreate(env, res)
			if err != nil {
				fprintf(env.Stderr, "error: %v\n", err)
			}
			return ExitCode(err)
		},
	}
	s.Run(ctx, *runNow)
	if stop != nil {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		stop(sctx)
		cancel()
	}
	return finish(ctx, env, app, nil)
}

// healthcheck calls the readiness endpoint of the admin server (decision D10 of
// plan 002).
func healthcheck(ctx context.Context, args []string, env Env) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "", "address of the admin server")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	if *addr == "" && env.AdminAddr != nil {
		*addr = env.AdminAddr()
	}
	if *addr == "" {
		*addr = ":9090"
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil {
		return usageError(env, "the address of the admin server is not valid: "+*addr)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/readyz", http.NoBody)
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
		return ExitError
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
		return ExitError
	}
	defer resp.Body.Close() //nolint:errcheck // A read-only body.
	if resp.StatusCode != http.StatusOK {
		fprintf(env.Stderr, "error: the admin server is not ready, status %d\n", resp.StatusCode)
		return ExitError
	}
	return ExitOK
}

// keygen makes an age key pair (decision D5 of plan 002). It writes the identity
// to a new file with the mode 0600 and prints the recipient. It never prints the
// identity.
func keygen(args []string, env Env) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "path of the new identity file")
	if !parse(env, fs, args) {
		return ExitUsage
	}
	if *out == "" {
		return usageError(env, "keygen needs --out <file>")
	}
	if env.Keygen == nil {
		fprintf(env.Stderr, "error: keygen is not available\n")
		return ExitError
	}
	if _, err := os.Lstat(*out); err == nil {
		fprintf(env.Stderr, "error: %s exists, keygen does not change an existing file\n", *out)
		return ExitUsage
	}
	identity, recipient, err := env.Keygen()
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
		return ExitError
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // The operator sets the path.
	if err != nil {
		fprintf(env.Stderr, "error: %v\n", err)
		if errors.Is(err, os.ErrExist) {
			return ExitUsage
		}
		return ExitError
	}
	_, werr := fmt.Fprintf(f, "# created: %s\n# public key: %s\n%s\n", time.Now().UTC().Format(time.RFC3339), recipient, identity)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(*out)
		fprintf(env.Stderr, "error: write the identity file: %v\n", err)
		return ExitError
	}
	fprintln(env.Stdout, recipient)
	return ExitOK
}

// The helpers ignore the write errors of the terminal.
func fprintf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
func fprintln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }
func fprint(w io.Writer, a ...any)                 { _, _ = fmt.Fprint(w, a...) }
