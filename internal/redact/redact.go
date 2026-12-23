// Package redact hides credentials in free text: log lines, events and
// container messages that are quoted as evidence, shown on a page or
// exported. It recognises credentials by how they are written (password=…,
// a URL with a password, an Authorization header, well-known token shapes);
// a password written as ordinary prose cannot be told from other words.
package redact

import (
	"regexp"
	"strings"
)

// Mask replaces a hidden value.
const Mask = "****"

const keyName = `[\w.\-]*(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key(?:[_-]?id)?|account[_-]?key|secret[_-]?key|private[_-]?key|credentials?)`

var (
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)

	// scheme://user:pass@host. The password may itself hold an @.
	urlPassword = regexp.MustCompile(`(://[^/@\s:]*):[^\s/"']+@`)
	// user:pass@tcp(host:3306), the Go MySQL driver's form.
	dsnPassword = regexp.MustCompile(`([\w.\-]+):[^\s]+@(tcp|unix)\(`)

	authHeader = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\\*["']?\s*[:=]\s*\\*["']?(?:(?:bearer|basic|token|digest|negotiate)\s+)?)[^\s"'\\,]+`)
	bearer     = regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/=\-]{8,}`)

	// Shapes that are credentials wherever they appear.
	known = regexp.MustCompile(`\beyJ[\w\-]{5,}\.[\w\-]{5,}(?:\.[\w\-]*)?|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_\w{20,}|\bglpat-[\w\-]{15,}|\bxox[abprs]-[\w\-]{10,}|\bsk-[\w\-]{20,}`)

	// key="value with spaces", 'value' or, inside JSON in a string, \"value\".
	quoted = regexp.MustCompile(`(?i)(` + keyName + `\\*["']?\s*[:=]\s*)(\\+"[^"]*"|"(?:\\.|[^"\\])*"?|'(?:\\.|[^'\\])*'?)`)
	// key=value and --key=value.
	equals = regexp.MustCompile(`(?i)(` + keyName + `=)([^\s"'&;]+)`)
	// --password value.
	flag = regexp.MustCompile(`(?i)(--` + keyName + `\s+)([^\s"'\-][^\s"']*)`)
	// key: value, with what follows, to tell a value from a sentence.
	colon = regexp.MustCompile(`(?i)(` + keyName + `["']?:[ \t]*)([^\s"',;}\]]+)([ \t]+[A-Za-z][\w.\-]*[:=]|[ \t]+\S)?`)

	digit = regexp.MustCompile(`\d`)
	// placeholder is a value to fill in, as suggested commands print it.
	placeholder = regexp.MustCompile(`^<[\w .\-]+>$`)
)

// prose are words that follow "token:" or "password:" in an error message
// and say what is wrong with it.
var prose = map[string]bool{
	"absent": true, "authentication": true, "bad": true, "cannot": true, "denied": true, "empty": true, "expired": true,
	"failed": true, "false": true, "forbidden": true, "incorrect": true, "invalid": true, "malformed": true, "mismatch": true,
	"missing": true, "nil": true, "none": true, "not": true, "null": true, "rejected": true, "required": true, "revoked": true,
	"true": true, "unauthorized": true, "undefined": true, "unexpected": true, "unset": true, "unsupported": true,
}

func keep(v string) bool {
	return v == "" || strings.HasPrefix(v, Mask) || strings.HasPrefix(v, "••••") || placeholder.MatchString(v)
}

// URL hides the password in every URL in s.
func URL(s string) string { return urlPassword.ReplaceAllString(s, "$1:"+Mask+"@") }

// Text hides the credentials it recognises in s. Line breaks are kept, and
// masking a text twice changes nothing.
func Text(s string) string {
	if s == "" {
		return s
	}
	s = privateKey.ReplaceAllStringFunc(s, func(m string) string {
		return "[private key hidden]" + strings.Repeat("\n", strings.Count(m, "\n"))
	})
	s = URL(s)
	s = dsnPassword.ReplaceAllString(s, "$1:"+Mask+"@$2(")
	s = authHeader.ReplaceAllString(s, "${1}"+Mask)
	s = bearer.ReplaceAllString(s, "${1}"+Mask)
	s = known.ReplaceAllString(s, Mask)
	s = sub(quoted, s, func(g []string) string {
		v := g[2]
		open := v[:strings.IndexAny(v, `"'`)+1]
		body := strings.Trim(v, `\"'`)
		if keep(body) {
			return v
		}
		return open + Mask + open
	})
	s = sub(equals, s, func(g []string) string {
		if keep(g[2]) {
			return g[2]
		}
		return Mask
	})
	s = sub(flag, s, func(g []string) string {
		if keep(g[2]) {
			return g[2]
		}
		return Mask
	})
	s = sub(colon, s, func(g []string) string {
		v, rest := g[2], g[3]
		if keep(v) || prose[strings.ToLower(strings.TrimRight(v, ".:!"))] {
			return v + rest
		}
		next := strings.TrimSpace(rest)
		// A lone word is a value; a word with more words after it is a
		// sentence, unless it has a digit or another key follows.
		if next == "" || digit.MatchString(v) || strings.HasSuffix(next, ":") || strings.HasSuffix(next, "=") {
			return Mask + rest
		}
		return v + rest
	})
	return s
}

// sub replaces what follows group 1 of every match with f's answer.
func sub(re *regexp.Regexp, s string, f func(groups []string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		g := re.FindStringSubmatch(m)
		return g[1] + f(g)
	})
}
