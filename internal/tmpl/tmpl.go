// Package tmpl substitutes environment variables in text, like envsubst but only in the
// braced form, so "$host" in an nginx config stays untouched:
//
//	${VAR}           value of VAR; error if unset
//	${VAR:-default}  default if VAR is unset or empty
//	${VAR:?message}  error with message if VAR is unset or empty
//	$${              a literal "${"
package tmpl

import (
	"fmt"
	"regexp"
	"strings"
)

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// MissingError reports a variable that has to be set and is not.
type MissingError struct{ Name, Msg string }

func (e *MissingError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("%s is not set (use ${%s:-} for empty, $${%s} for the literal text)", e.Name, e.Name, e.Name)
	}
	return e.Name + ": " + e.Msg
}

// Expand returns s with its variables replaced by what lookup returns.
func Expand(s string, lookup func(string) (string, bool)) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		if i > 0 && s[i-1] == '$' {
			b.WriteString(s[:i]) // keeps one "$" of "$${"
			b.WriteString("{")
			s = s[i+2:]
			continue
		}
		b.WriteString(s[:i])
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return "", fmt.Errorf("unclosed ${ at %q", truncate(s[i:]))
		}
		expr := s[i+2 : i+end]
		s = s[i+end+1:]

		name, op, arg := expr, "", ""
		if j := strings.Index(expr, ":"); j >= 0 && j+1 < len(expr) && (expr[j+1] == '-' || expr[j+1] == '?') {
			name, op, arg = expr[:j], expr[j:j+2], expr[j+2:]
		}
		if !nameRe.MatchString(name) {
			return "", fmt.Errorf("bad variable reference ${%s} (write $${ for a literal ${)", expr)
		}
		v, ok := lookup(name)
		switch {
		case op == ":-" && v == "":
			v = arg
		case op == ":?" && v == "":
			if arg == "" {
				arg = "required"
			}
			return "", &MissingError{name, arg}
		case op == "" && !ok:
			return "", &MissingError{name, ""}
		}
		b.WriteString(v)
	}
}

func truncate(s string) string {
	if len(s) > 20 {
		return s[:20] + "…"
	}
	return s
}
