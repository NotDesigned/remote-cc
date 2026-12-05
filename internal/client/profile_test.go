package client

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"remote-cc/internal/atomicfile"
)

// tempConfig points os.UserConfigDir at a fresh directory on every OS
// (XDG_CONFIG_HOME on Linux, HOME on macOS, AppData on Windows) and returns
// the profile file's path there.
func tempConfig(t *testing.T) string {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "rcc", "profile")
}

func TestMachineProfileStable(t *testing.T) {
	tempConfig(t)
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
	f := tempConfig(t)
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
	os.WriteFile(f, []byte("mine\n"), 0o600)
	if p, _ := machineProfile(); p != "mine" {
		t.Fatalf("existing profile replaced: %q", p)
	}
	os.WriteFile(f, []byte("../bad\n"), 0o600) // damaged: a new one
	if p, _ := machineProfile(); p == "../bad" || !validProfile(p) {
		t.Fatalf("damaged profile kept: %q", p)
	}
}

// The first-run race in order: rcc B finds no profile and waits on the
// lock while rcc A writes one and reads it again. B must take A's profile
// without replacing the file; on Windows that rename fails ("Access is
// denied") while A has the file open.
func TestMachineProfileWaiterKeepsFile(t *testing.T) {
	f := tempConfig(t)
	os.MkdirAll(filepath.Dir(f), 0o700)
	unlock, err := atomicfile.Lock(f) // A
	if err != nil {
		t.Fatal(err)
	}
	var got string
	done := make(chan error, 1)
	go func() { // B
		var err error
		got, err = machineProfile()
		done <- err
	}()
	time.Sleep(200 * time.Millisecond) // B misses the file and waits on the lock
	os.WriteFile(f, []byte("first-0123abcd\n"), 0o600)
	before, _ := os.Stat(f)
	r, err := os.Open(f) // A reading it again
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	unlock()
	if err := <-done; err != nil || got != "first-0123abcd" {
		t.Fatalf("got %q, %v", got, err)
	}
	if after, _ := os.Stat(f); !os.SameFile(before, after) {
		t.Fatal("the profile file was replaced")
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
