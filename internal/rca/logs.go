package rca

import (
	"regexp"
	"strings"

	"github.com/magnuscloud/k-vista/internal/redact"
)

const (
	logTailLines  = 300
	logLimitBytes = 256 << 10
	maxErrorLines = 15
	tailKeep      = 12
	maxLineLen    = 400
)

// errorLine matches log lines that report a problem. It is deliberately
// broad; the rules decide what a line means.
var errorLine = regexp.MustCompile(`(?i)(\berror\b|\berr\b|\[error\]|level=error|"level":"error"|\bfatal\b|\bpanic\b|exception|traceback|\bfailed\b|failure|refused|timed? ?out|\bdenied\b|\bunauthori[sz]ed\b|forbidden|not found|no such|cannot|can't|could not|couldn't|unable to|invalid|missing|out of memory|oom|killed|segmentation fault|\bcrit(ical)?\b|\bsevere\b)`)

// noise are lines that match errorLine but say nothing is wrong.
var noise = regexp.MustCompile(`(?i)(\b0 errors?\b|no errors?\b|error[_ ]?count[=:]\s*0|errors?=0\b|"error":null|"error":""|healthy|\blevel=(info|debug)\b.*\bsucceeded\b)`)

// timestampPrefix strips a leading timestamp so identical lines with
// different times are de-duplicated.
var timestampPrefix = regexp.MustCompile(`^\s*\[?\d{4}-\d{2}-\d{2}[T ][0-9:.,]+(Z|[+-]\d{2}:?\d{2})?\]?\s*`)

// reduceLog picks out the error lines and keeps the tail. Credentials are
// hidden first, before lines are cut, so half a password is never left.
func reduceLog(container string, previous bool, text string) ContainerLog {
	cl := ContainerLog{Container: container, Previous: previous, ErrorLines: []LogLine{}, Tail: []string{}}
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if text == "" {
		return cl
	}
	text = redact.Text(text)
	lines := strings.Split(text, "\n")
	cl.Lines = len(lines)
	index := map[string]int{} // normalised text -> position in ErrorLines
	for i, l := range lines {
		l = clip(strings.TrimSpace(l))
		if l == "" || !errorLine.MatchString(l) || noise.MatchString(l) {
			continue
		}
		key := timestampPrefix.ReplaceAllString(l, "")
		if at, ok := index[key]; ok {
			cl.ErrorLines[at].Repeat++
			continue
		}
		if len(cl.ErrorLines) == maxErrorLines {
			// Keep the newest errors: drop the oldest.
			delete(index, timestampPrefix.ReplaceAllString(cl.ErrorLines[0].Text, ""))
			cl.ErrorLines = cl.ErrorLines[1:]
			for k, v := range index {
				index[k] = v - 1
			}
		}
		index[key] = len(cl.ErrorLines)
		cl.ErrorLines = append(cl.ErrorLines, LogLine{N: i + 1, Text: l})
	}
	start := len(lines) - tailKeep
	if start < 0 {
		start = 0
	}
	for _, l := range lines[start:] {
		cl.Tail = append(cl.Tail, clip(l))
	}
	return cl
}

func clip(s string) string {
	if len(s) > maxLineLen {
		return s[:maxLineLen] + "…"
	}
	return s
}
