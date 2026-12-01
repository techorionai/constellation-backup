package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var dumpVersion = regexp.MustCompile(`(\d+)(?:\.\d+)*`)

// DumpMajor reads the major version from the output of pg_dump --version, for
// example "pg_dump (PostgreSQL) 18.7".
func DumpMajor(output string) (int, error) {
	rest := output
	if i := strings.LastIndex(output, ")"); i >= 0 {
		rest = output[i+1:]
	}
	m := dumpVersion.FindStringSubmatch(rest)
	if m == nil {
		return 0, fmt.Errorf("cannot read the pg_dump version from %q", output)
	}
	return strconv.Atoi(m[1])
}

// ServerMajor returns the major version of server_version_num, for example 18
// for 180007.
func ServerMajor(versionNum int) int { return versionNum / 10000 }

// CheckVersions refuses a pg_dump that is older than the server (decision D4).
func CheckVersions(dumpMajor, serverMajor int) error {
	if dumpMajor < serverMajor {
		return fmt.Errorf("pg_dump %d is older than server %d", dumpMajor, serverMajor)
	}
	return nil
}
