package cli

import (
	"strings"
	"testing"
)

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8080": true, "localhost:9100": true, "[::1]:80": true,
		"0.0.0.0:8080": false, ":8080": false, "[::]:8080": false, "192.168.1.5:8080": false, "example.com:80": false, "8080": false, "": false,
	} {
		if got := isLoopback(addr); got != want {
			t.Errorf("isLoopback(%q) = %v", addr, got)
		}
	}
}

// K-Vista has no sign-in, so serve must not listen where others can reach it.
func TestServeRefusesNonLocalAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "[::]:0"} {
		cmd := newServeCommand(&globalOptions{demo: true})
		cmd.SetArgs([]string{"--addr", addr})
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "only on your own computer") {
			t.Errorf("serve --addr %s: %v", addr, err)
		}
	}
}
