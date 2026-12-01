// Package services is the composition root. It makes the adapters and the use
// cases and connects them.
package services

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/techorionai/constellation-platform-go/telemetry"

	"github.com/techorionai/constellation-backup/internal/adapters/localdir"
	"github.com/techorionai/constellation-backup/internal/adapters/pgtools"
	"github.com/techorionai/constellation-backup/internal/adapters/postgres"
	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/app/queries"
	"github.com/techorionai/constellation-backup/internal/config"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/handlers/cli"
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

	s := cfg.Server
	cat := postgres.New(postgres.Conn{
		Host: s.Host, Port: s.Port, User: user, Password: password, SSLMode: s.SSLMode,
		SSLRootCert: s.SSLRootCert, ConnectTimeout: s.ConnectTimeout.Std(), Maintenance: s.MaintenanceDatabase,
	})
	tools := pgtools.New(pgtools.Conn{
		Host: s.Host, Port: s.Port, User: user, Password: password, SSLMode: s.SSLMode,
		SSLRootCert: s.SSLRootCert, ConnectTimeout: s.ConnectTimeout.Std(), LockWait: cfg.LockWaitTimeout.Std(),
	})
	store := localdir.New(cfg.Target.Path)
	deps := commands.Deps{
		Catalog: cat, Dumper: tools, Target: store, Obs: instruments, Now: time.Now, CLIVersion: version,
	}
	return &cli.App{
		Create: &commands.CreateBackup{Deps: deps, Config: commands.CreateConfig{
			Discover: cfg.Discover, Exclude: cfg.Exclude, Databases: cfg.Databases,
			Maintenance: s.MaintenanceDatabase, Keep: cfg.Retention.Keep,
		}},
		Restore: &commands.RestoreBackup{Deps: deps},
		Prune:   &commands.Prune{Deps: deps, Keep: cfg.Retention.Keep},
		List:    &queries.ListSets{Target: store},
		Check: &queries.CheckConfig{
			Catalog: cat, Dumper: tools, Target: store, Discover: cfg.Discover, Exclude: cfg.Exclude,
			Databases: cfg.Databases, Maintenance: s.MaintenanceDatabase,
		},
		Close: func(ctx context.Context) {
			cat.Close()
			// The one-shot process must flush the telemetry before exit.
			_ = prov.Shutdown(ctx)
		},
	}, nil
}
