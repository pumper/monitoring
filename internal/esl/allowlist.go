package esl

import (
	"fmt"
	"regexp"
	"strings"
)

// The ONLY api commands this project may send to FreeSWITCH. All are read-only.
// Anything else is refused before a byte reaches the socket. Do not extend this
// list with anything that originates, bridges, transfers, hangs up, reloads,
// kills or changes configuration.
var allowedExact = map[string]bool{
	"status":              true,
	"show channels count": true,
	"show calls count":    true,
	"sofia status":        true,
	"sofia xmlstatus":     true,
}

// Names of profiles and gateways as FreeSWITCH accepts them; deliberately
// excludes whitespace and shell/ESL metacharacters so that an argument cannot
// smuggle a second command.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9_.:@\-]{1,128}$`)

// ErrNotAllowed is returned for any command outside the allowlist.
type ErrNotAllowed struct{ Cmd string }

func (e ErrNotAllowed) Error() string {
	return fmt.Sprintf("esl: command not in read-only allowlist: %q", e.Cmd)
}

// CheckAllowed reports whether cmd is an allowlisted read-only api command.
func CheckAllowed(cmd string) error {
	if strings.ContainsAny(cmd, "\r\n\x00") || cmd != strings.TrimSpace(cmd) {
		return ErrNotAllowed{cmd}
	}
	if allowedExact[cmd] {
		return nil
	}
	f := strings.Split(cmd, " ")
	if len(f) == 4 && f[0] == "sofia" && f[1] == "xmlstatus" &&
		(f[2] == "profile" || f[2] == "gateway") && nameRe.MatchString(f[3]) {
		return nil
	}
	return ErrNotAllowed{cmd}
}

// Allowed event names for subscription. Never "ALL".
var eventNameRe = regexp.MustCompile(`^[A-Z_]{3,40}$`)
var subclassRe = regexp.MustCompile(`^[a-z_]+::[a-z_]+$`)

func buildEventCmd(names, subclasses []string) (string, error) {
	var b strings.Builder
	b.WriteString("event plain")
	for _, n := range names {
		if !eventNameRe.MatchString(n) || n == "ALL" || n == "CUSTOM" {
			return "", fmt.Errorf("esl: invalid event name %q", n)
		}
		b.WriteString(" " + n)
	}
	if len(subclasses) > 0 {
		b.WriteString(" CUSTOM")
		for _, s := range subclasses {
			if !subclassRe.MatchString(s) {
				return "", fmt.Errorf("esl: invalid subclass %q", s)
			}
			b.WriteString(" " + s)
		}
	}
	return b.String(), nil
}
