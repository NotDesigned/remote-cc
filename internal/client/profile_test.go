package client

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMachineProfileStable(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	a, err := machineProfile()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := machineProfile()
	if a != b || !validProfile(a) || !strings.Contains(a, "-") {
		t.Fatalf("profile %q / %q", a, b)
	}
}

// Sessions starting at once on a new computer agree on one profile, and an
// existing one is never replaced.
func TestMachineProfileConcurrent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	got := make([]string, 8)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = machineProfile()
		}()
	}
	wg.Wait()
	for _, p := range got {
		if p != got[0] || !validProfile(p) {
			t.Fatalf("profiles differ: %q", got)
		}
	}
	dir, _ := os.UserConfigDir()
	f := filepath.Join(dir, "rcc", "profile")
	os.WriteFile(f, []byte("mine\n"), 0o600)
	if p, _ := machineProfile(); p != "mine" {
		t.Fatalf("existing profile replaced: %q", p)
	}
	os.WriteFile(f, []byte("../bad\n"), 0o600) // damaged: a new one
	if p, _ := machineProfile(); p == "../bad" || !validProfile(p) {
		t.Fatalf("damaged profile kept: %q", p)
	}
}

func TestValidProfile(t *testing.T) {
	for _, p := range []string{"laptop", "work-pc.2", "a_b"} {
		if !validProfile(p) {
			t.Errorf("%q should be valid", p)
		}
	}
	for _, p := range []string{"", "..", "a/b", "x y", "$(id)"} {
		if validProfile(p) {
			t.Errorf("%q should be invalid", p)
		}
	}
}
