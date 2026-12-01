package domain

import "strings"

// ParseACLItem splits one aclitem of PostgreSQL, for example
// "svc=CTc/owner". The grantee is empty for PUBLIC.
func ParseACLItem(item string) (grantee, privileges, grantor string, ok bool) {
	grantee, rest, ok := cutRole(item)
	if !ok || !strings.HasPrefix(rest, "=") {
		return "", "", "", false
	}
	rest = rest[1:]
	slash := strings.Index(rest, "/")
	if slash < 0 {
		return "", "", "", false
	}
	privileges = rest[:slash]
	grantor, tail, ok := cutRole(rest[slash+1:])
	if !ok || tail != "" {
		return "", "", "", false
	}
	return grantee, privileges, grantor, true
}

// cutRole reads a role name, which can be quoted, from the start of s.
func cutRole(s string) (role, rest string, ok bool) {
	if !strings.HasPrefix(s, `"`) {
		i := strings.IndexAny(s, "=/")
		if i < 0 {
			return s, "", true
		}
		return s[:i], s[i:], true
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] == '"' {
			if i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('"')
				i++
				continue
			}
			return b.String(), s[i+1:], true
		}
		b.WriteByte(s[i])
	}
	return "", "", false
}

// Roles returns the roles that the database ACL names, without PUBLIC.
func (p Properties) Roles() []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range p.ACL {
		grantee, _, grantor, ok := ParseACLItem(item)
		if !ok {
			continue
		}
		for _, r := range []string{grantee, grantor} {
			if r != "" && !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}
