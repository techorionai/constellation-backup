package config_test

import (
	"strings"
	"testing"
)

const s3Base = `server:
  host: postgres
  user: backup
discover: true
target:
  type: s3
  bucket: constellation-backups
`

func s3With(extra string) string { return s3Base + extra }

// P2U1: the S3 target. Each valid case loads. Each other case gives an error
// with the field name.
func TestP2U1_S3Target(t *testing.T) {
	full := s3Base + `  prefix: prod
  region: eu-west-1
  endpoint: https://s3.example.test
  usePathStyle: true
  partSize: 5MiB
  accessKeyIdFile: /run/secrets/a
  secretAccessKeyFile: /run/secrets/b
`
	valid := []string{
		full,
		strings.Replace(full, "5MiB", "512MiB", 1),
		s3Base,
		s3With("  prefix: \"\"\n"),
		s3With("  prefix: a/b\n"),
	}
	for i, text := range valid {
		cfg, err := parse(t, text, nil)
		if err != nil {
			t.Errorf("valid case %d: %v", i, err)
			continue
		}
		if cfg.Target.Type != "s3" {
			t.Errorf("valid case %d: type %q", i, cfg.Target.Type)
		}
	}
	cfg, err := parse(t, s3Base, nil)
	if err != nil || cfg.Target.PartSizeBytes() != 16<<20 || cfg.Target.Region != "us-east-1" {
		t.Fatalf("defaults: %+v, %v", cfg, err)
	}

	bad := []struct{ name, text, field string }{
		{"4MiB", s3With("  partSize: 4MiB\n"), "target.partSize"},
		{"513MiB", s3With("  partSize: 513MiB\n"), "target.partSize"},
		{"no unit", s3With("  partSize: 16\n"), "target.partSize"},
		{"MB", s3With("  partSize: 16MB\n"), "target.partSize"},
		{"no bucket", strings.Replace(s3Base, "  bucket: constellation-backups\n", "", 1), "target.bucket"},
		{"one credential file", s3With("  accessKeyIdFile: /run/secrets/a\n"), "target.accessKeyIdFile"},
		{"leading slash", s3With("  prefix: /prod\n"), "target.prefix"},
		{"trailing slash", s3With("  prefix: prod/\n"), "target.prefix"},
		{"dotdot", s3With("  prefix: a/../b\n"), "target.prefix"},
		{"backslash", s3With("  prefix: 'a" + string(rune(92)) + "b'\n"), "target.prefix"},
		{"endpoint", s3With("  endpoint: ftp://x\n"), "target.endpoint"},
		{"type", strings.Replace(s3Base, "type: s3", "type: gcs", 1), "target.type"},
	}
	for _, tc := range bad {
		_, err := parse(t, tc.text, nil)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: err = %v, want the field %s", tc.name, err, tc.field)
		}
	}
}

// P2U2: encryption and schedule settings.
func TestP2U2_EncryptionSchedule(t *testing.T) {
	const rec = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	bad := []struct{ name, text, field string }{
		{"bad recipient", base + "encryption:\n  recipients: [nope]\n", "encryption.recipients"},
		{"both", base + "encryption:\n  recipients: [age1x]\n  recipientsFile: /x\n", "encryption.recipients"},
		{"bad cron", base + "schedule:\n  cron: \"61 * * * *\"\n", "schedule.cron"},
		{"cron fields", base + "schedule:\n  cron: \"* * * *\"\n", "schedule.cron"},
		{"cron descriptor", base + "schedule:\n  cron: \"@daily\"\n", "schedule.cron"},
		{"stop timeout", base + "schedule:\n  stopTimeout: 0s\n", "schedule.stopTimeout"},
	}
	for _, tc := range bad {
		_, err := parse(t, tc.text, nil)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: err = %v, want the field %s", tc.name, err, tc.field)
		}
	}
	_ = rec
	cfg, err := parse(t, base, nil)
	if err != nil || cfg.Schedule.Cron != "0 2 * * *" || cfg.Schedule.StopTimeout.Std().Minutes() != 30 {
		t.Fatalf("defaults: %+v, %v", cfg.Schedule, err)
	}
	if cfg.Encryption.Enabled() {
		t.Fatal("encryption must be off by default")
	}
	if _, err := parse(t, base+"schedule:\n  cron: \"*/5 1-3 * * 1,2\"\n", nil); err != nil {
		t.Fatal(err)
	}
}
