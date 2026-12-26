package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"remote-cc/internal/atomicfile"
	"remote-cc/internal/remote"
	"remote-cc/internal/table"
)

// knownServer is a server this machine administers: the Docker host as reached
// for admin commands (server setup, server update, …). It is remembered so
// that `server update --all` can visit every one.
type knownServer struct {
	Dest       string   `json:"dest"`
	Args       []string `json:"args,omitempty"` // ssh options given on the command line
	InstallDir string   `json:"install_dir"`
}

func (k knownServer) key() string { return k.Dest + "|" + k.InstallDir }

func knownPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	d := filepath.Join(home, ".ssh", "remote-cc")
	return filepath.Join(d, "servers.json"), os.MkdirAll(d, 0o700)
}

// loadKnown lists the remembered servers.
func loadKnown() ([]knownServer, error) {
	p, err := knownPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ks []knownServer
	if err := json.Unmarshal(b, &ks); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	for i, k := range ks {
		if k.InstallDir != "" { // kept as it was typed by rcc <= 0.11
			ks[i].InstallDir = path.Clean(k.InstallDir)
		}
	}
	return ks, nil
}

func saveKnown(ks []knownServer) error {
	p, err := knownPath()
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(ks, "", "  ")
	return atomicfile.Write(p, append(b, '\n'), 0o600)
}

// updateKnown changes the remembered servers under a lock, so two admin
// commands at once never lose each other's change.
func updateKnown(fn func([]knownServer) []knownServer) error {
	p, err := knownPath()
	if err != nil {
		return err
	}
	unlock, err := atomicfile.Lock(p)
	if err != nil {
		return err
	}
	defer unlock()
	ks, err := loadKnown()
	if err != nil {
		return err
	}
	return saveKnown(fn(ks))
}

// remember records c as a known server (best effort: a failure only warns).
func remember(c Config) {
	k := knownServer{Dest: c.Dest, Args: c.Args, InstallDir: c.InstallDir}
	err := updateKnown(func(ks []knownServer) []knownServer {
		ks = slices.DeleteFunc(ks, func(x knownServer) bool { return x.key() == k.key() })
		return append(ks, k)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "rcc: warning: could not remember this server for server update --all: %v\n", err)
	}
}

// Forget drops remembered servers whose destination is dest (and install
// dir, if given). It reports how many were dropped.
func Forget(dest, installDir string) (int, error) {
	dropped := 0
	err := updateKnown(func(ks []knownServer) []knownServer {
		n := len(ks)
		ks = slices.DeleteFunc(ks, func(x knownServer) bool {
			return x.Dest == dest && (installDir == "" || x.InstallDir == installDir)
		})
		dropped = n - len(ks)
		return ks
	})
	return dropped, err
}

// ListKnown prints the remembered servers.
func ListKnown() error {
	ks, err := loadKnown()
	if err != nil {
		return err
	}
	if len(ks) == 0 {
		fmt.Println("no servers remembered yet; server setup, server init, server update and server migrate add them")
		return nil
	}
	var rows [][]string
	for _, k := range ks {
		rows = append(rows, []string{k.Dest, k.InstallDir, strings.Join(k.Args, " ")})
	}
	table.Print(os.Stdout, []string{"SERVER", "INSTALL DIR", "SSH OPTIONS"}, rows)
	return nil
}

// UpdateAll runs Update on every remembered server, one after another, and
// reports each outcome. base supplies -v, --image and similar settings.
func UpdateAll(base Config, force bool) error {
	ks, err := loadKnown()
	if err != nil {
		return err
	}
	if len(ks) == 0 {
		return fmt.Errorf("no servers remembered yet: run `%s server update SERVER` once for each (server setup, server init and server migrate also remember them)", remote.Prog)
	}
	type outcome struct {
		k   knownServer
		err error
	}
	var res []outcome
	for i, k := range ks {
		fmt.Fprintf(os.Stderr, "\n=== [%d/%d] %s (%s)\n", i+1, len(ks), k.Dest, k.InstallDir)
		c := base
		c.Target = remote.Target{SSH: base.SSH, Args: k.Args, Dest: k.Dest, Verbose: base.Verbose}
		c.InstallDir = k.InstallDir
		err := Update(c, force)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rcc:", err)
		}
		res = append(res, outcome{k, err})
	}
	fmt.Println("\nsummary:")
	failed := 0
	for _, r := range res {
		st := "ok"
		if r.err != nil {
			st, failed = "FAILED: "+firstLine(r.err.Error()), failed+1
		}
		name := r.k.Dest
		if r.k.InstallDir != defaultInstallDir {
			name += " " + r.k.InstallDir
		}
		fmt.Printf("  %-40s %s\n", name, st)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d servers failed", failed, len(res))
	}
	return nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}
