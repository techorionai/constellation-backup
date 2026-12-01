// Package services is the composition root. It makes the adapters and the use
// cases and connects them.
package services

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/techorionai/constellation-platform-go/health"
	"github.com/techorionai/constellation-platform-go/telemetry"

	"github.com/techorionai/constellation-backup/internal/adapters/agecrypt"
	"github.com/techorionai/constellation-backup/internal/adapters/localdir"
	"github.com/techorionai/constellation-backup/internal/adapters/pgtools"
	"github.com/techorionai/constellation-backup/internal/adapters/postgres"
	"github.com/techorionai/constellation-backup/internal/adapters/s3target"
	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/app/queries"
	"github.com/techorionai/constellation-backup/internal/config"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/handlers/cli"
	"github.com/techorionai/constellation-backup/internal/ports/crypto"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// serviceName is the name of the tool in the telemetry.
const serviceName = "constellation-backup"

// Builder returns the function that makes the App of one run.
func Builder(version string) cli.Builder {
	return func(ctx context.Context, o cli.Options) (*cli.App, error) {
		return build(ctx, version, o)
	}
}

// DumpVersion returns the version line of pg_dump.
func DumpVersion(ctx context.Context) (string, error) {
	return pgtools.New(pgtools.Conn{}).Version(ctx)
}

// Keygen makes a new age identity for the command keygen.
func Keygen() (identity, recipient string, err error) { return agecrypt.Generate() }

// AdminAddr returns the address of the admin server (BACKUP_ADMIN__ADDR) for the
// command healthcheck. It returns an empty text if the environment is not
// valid.
func AdminAddr() string {
	env, err := config.LoadEnv()
	if err != nil {
		return ""
	}
	return env.Admin.Addr
}

func usage(err error) error { return fmt.Errorf("%w: %w", domain.ErrUsage, err) }

func build(ctx context.Context, version string, o cli.Options) (*cli.App, error) {
	env, err := config.LoadEnv()
	if err != nil {
		return nil, usage(err)
	}
	level, _ := env.Level()
	path := o.ConfigPath
	if path == "" {
		path = env.Config
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, usage(err)
	}

	user := cfg.Server.User
	pwFile, pwEnv := cfg.Server.PasswordFile, cfg.Server.PasswordEnv
	if o.User != "" {
		user = o.User
	}
	if o.PasswordFile != "" || o.PasswordEnv != "" || o.User != "" {
		pwFile, pwEnv = o.PasswordFile, o.PasswordEnv
	}
	password, err := config.ReadPassword(pwFile, pwEnv, os.LookupEnv)
	if err != nil {
		return nil, usage(err)
	}

	prov, err := telemetry.Setup(ctx, telemetry.Options{ServiceName: serviceName, ServiceVersion: version, LogLevel: level})
	if err != nil {
		return nil, fmt.Errorf("set up the telemetry: %w", err)
	}
	instruments, err := obs.New(otel.Meter(serviceName), otel.Tracer(serviceName))
	if err != nil {
		return nil, err
	}

	enc, err := encrypterFor(cfg.Encryption)
	if err != nil {
		return nil, usage(err)
	}
	var dec crypto.Decrypter
	if idFile := firstNonEmpty(o.IdentityFile, cfg.Encryption.IdentityFile); idFile != "" {
		dec = agecrypt.NewDecrypter(idFile)
	}
	store, err := targetFor(ctx, cfg)
	if err != nil {
		return nil, usage(err)
	}

	s := cfg.Server
	cat := postgres.New(postgres.Conn{
		Host: s.Host, Port: s.Port, User: user, Password: password, SSLMode: s.SSLMode,
		SSLRootCert: s.SSLRootCert, ConnectTimeout: s.ConnectTimeout.Std(), Maintenance: s.MaintenanceDatabase,
	})
	tools := pgtools.New(pgtools.Conn{
		Host: s.Host, Port: s.Port, User: user, Password: password, SSLMode: s.SSLMode,
		SSLRootCert: s.SSLRootCert, ConnectTimeout: s.ConnectTimeout.Std(), LockWait: cfg.LockWaitTimeout.Std(),
	})
	deps := commands.Deps{
		Catalog: cat, Dumper: tools, Target: store, Obs: instruments, Now: time.Now, CLIVersion: version,
	}
	check := &queries.CheckConfig{
		Catalog: cat, Dumper: tools, Target: store, Discover: cfg.Discover, Exclude: cfg.Exclude,
		Databases: cfg.Databases, Maintenance: s.MaintenanceDatabase, Encrypter: enc,
	}
	sched, err := config.ParseCron(cfg.Schedule.Cron)
	if err != nil {
		return nil, usage(fmt.Errorf("schedule.cron: %w", err))
	}
	last := &queries.LastSuccess{Target: store, Obs: instruments}
	return &cli.App{
		Create: &commands.CreateBackup{Deps: deps, Encrypter: enc, Config: commands.CreateConfig{
			Discover: cfg.Discover, Exclude: cfg.Exclude, Databases: cfg.Databases,
			Maintenance: s.MaintenanceDatabase, Keep: cfg.Retention.Keep,
			RequireEncryption: cfg.Target.Type == "s3" && !cfg.Encryption.AllowUnencrypted,
		}},
		Restore: &commands.RestoreBackup{Deps: deps, Decrypter: dec},
		Prune:   &commands.Prune{Deps: deps, Keep: cfg.Retention.Keep},
		List:    &queries.ListSets{Target: store},
		Check:   check,
		Schedule: &cli.ScheduleApp{
			Schedule: sched, StopTimeout: cfg.Schedule.StopTimeout.Std(),
			Skipped: instruments.ScheduleSkipped,
			Start:   startSchedule(env.Admin, check, last),
		},
		Close: func(ctx context.Context) {
			cat.Close()
			// The one-shot process must flush the telemetry before exit.
			_ = prov.Shutdown(ctx)
		},
	}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// encrypterFor makes the encrypter from the recipients of the config or of the
// recipients file. It returns nil if the config has no recipient. A recipient
// that does not parse is an error.
func encrypterFor(e config.Encryption) (crypto.Encrypter, error) {
	keys := e.Recipients
	if e.RecipientsFile != "" {
		var err error
		if keys, err = agecrypt.ReadRecipients(e.RecipientsFile); err != nil {
			return nil, fmt.Errorf("encryption.recipientsFile: %w", err)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	enc, err := agecrypt.NewEncrypter(keys)
	if err != nil {
		return nil, fmt.Errorf("encryption.recipients: %w", err)
	}
	return enc, nil
}

// targetFor makes the target of the config (decision D6 of plan 002).
func targetFor(ctx context.Context, cfg *config.Config) (target.Target, error) {
	t := cfg.Target
	if t.Type != "s3" {
		return localdir.New(t.Path), nil
	}
	id, err := config.ReadPassword(t.AccessKeyIDFile, "", os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("target.accessKeyIdFile: %w", err)
	}
	secret, err := config.ReadPassword(t.SecretAccessKeyFile, "", os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("target.secretAccessKeyFile: %w", err)
	}
	return s3target.New(ctx, s3target.Config{
		Bucket: t.Bucket, Prefix: t.Prefix, Region: t.Region, Endpoint: t.Endpoint,
		UsePathStyle: t.UsePathStyle, PartSize: t.PartSizeBytes(), AccessKeyID: id, SecretAccessKey: secret,
	})
}

// startSchedule returns the start function of the command schedule (decision
// D10 and D11 of plan 002). It starts the admin server, runs the config check
// and reads last_success, and then marks the server ready.
func startSchedule(admin health.Config, check *queries.CheckConfig, last *queries.LastSuccess) func(context.Context) (func(context.Context), error) {
	return func(ctx context.Context) (func(context.Context), error) {
		state := health.NewState()
		srv := health.NewServer(admin, state)
		serveErr := make(chan error, 1)
		go func() { serveErr <- srv.ListenAndServe() }()
		stop := func(c context.Context) {
			state.MarkDraining()
			_ = srv.Shutdown(c)
		}
		fail := func(err error) (func(context.Context), error) {
			stop(context.WithoutCancel(ctx))
			return nil, err
		}
		res, err := check.Execute(ctx)
		if err != nil {
			return fail(fmt.Errorf("config check at the start: %w", err))
		}
		slog.Info("config check passed", "server", res.ServerVersion, "databases", len(res.Databases), "sets", res.Sets)
		if _, _, err := last.Execute(ctx); err != nil {
			return fail(err)
		}
		select {
		case err := <-serveErr:
			if err != nil {
				return fail(fmt.Errorf("admin server: %w", err))
			}
		default:
		}
		state.MarkStarted()
		return stop, nil
	}
}
