//go:build linux

package session

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

// mountScript runs in a private mount namespace: it binds the history profile
// over the account's projects/ and history.jsonl, shows the account's config
// dir at ~/.claude, then becomes sshfs on stdio, mounting the project
// directory. Its parameters are the variables mountCmd sets.
//
//go:embed mount.sh
var mountScript string

// mountCmd runs mount.sh in a mount namespace of its own (unshare: more
// options for unshare).
func (c daemonConfig) mountCmd(unshare ...string) *exec.Cmd {
	cmd := exec.Command("unshare", append(unshare, "-m", "--propagation", "private", "sh", "-c", mountScript)...)
	cmd.Env = append(os.Environ(), "R="+c.Root, "PROF="+c.Prof, "CFG="+c.Cfg, "HOMECFG="+c.HomeCfg, "DEFCFG="+c.DefCfg,
		"SHARED="+c.Shared, "MANAGED="+c.Managed, "IDE="+filepath.Join(c.Run, "ide"), "NOTES="+filepath.Join(c.Run, "notes.md"),
		"SSHFS_OPTS="+sshfsOptions())
	return cmd
}

// sshfsOptions: the directory cache matters for speed: a listing brings every
// entry's attributes in one round trip, and without it each file costs its own
// round trip to the computer. Files also change there (commands and git run
// there), so it is kept short (5s), and "not found" is never cached (git
// creating a worktree and Claude checking it right after).
func sshfsOptions() string {
	return fmt.Sprintf("slave,dir_cache=yes,dcache_timeout=5,attr_timeout=1,entry_timeout=1,negative_timeout=0,uid=%d,gid=%d",
		os.Getuid(), os.Getgid())
}

// mount is a directory of the computer's, mounted here at the same path:
// sshfs, talking SFTP over the stream rcc opens for it. The mount point, an
// empty directory outside the session, stays when the session ends: another
// session may have its own mount there, in a namespace this one does not see,
// and removing the directory would take that mount away.
type mount struct {
	dir    string
	ready  chan struct{} // closed once it is mounted, or err says why not
	err    error
	cmd    *exec.Cmd     // sshfs, once started
	exited chan struct{} // closed when it has ended
}

func newMount(dir string) *mount {
	return &mount{dir: dir, ready: make(chan struct{}), exited: make(chan struct{})}
}

func (m *mount) signal(sig syscall.Signal) {
	if m.cmd == nil {
		return
	}
	select {
	case <-m.exited: // its pid may be another process's by now
	default:
		syscall.Kill(m.cmd.Process.Pid, sig)
	}
}

// inside runs a command in m's mount namespace.
func (m *mount) inside(args ...string) *exec.Cmd {
	return exec.Command("nsenter", append([]string{"-t", strconv.Itoa(m.cmd.Process.Pid), "-m", "--"}, args...)...)
}

// mountRoot mounts the project directory in a private mount namespace.
func (d *daemon) mountRoot(st *yamux.Stream) {
	if d.cfg.Root == "" {
		st.Close()
		return
	}
	d.mount(d.root, st, d.cfg.mountCmd(), func() {
		os.WriteFile(filepath.Join(d.cfg.Run, "pid"), []byte(strconv.Itoa(d.root.cmd.Process.Pid)+"\n"), 0o600)
	})
}

// mountExtra mounts one more directory (a kindExtra stream: its path, then
// SFTP) inside the session's mount namespace.
func (d *daemon) mountExtra(st *yamux.Stream) {
	dir, err := readLine(st, 4096)
	var m *mount
	for _, e := range d.extras {
		if e.dir == dir {
			m = e
		}
	}
	if err != nil || m == nil {
		st.Close()
		return
	}
	select {
	case <-d.root.ready:
	case <-d.finished:
	}
	if d.root.cmd == nil || d.root.err != nil {
		st.Close()
		return
	}
	d.mount(m, st, d.root.inside("sh", "-c", `mkdir -p "$1" && exec sshfs -f -o "$2" ":$1" "$1"`, "sh", dir, sshfsOptions()), func() {})
}

// mount runs cmd, which becomes sshfs, on st and settles m: mounted once the
// mount point answers inside the namespace. started runs once cmd has.
func (d *daemon) mount(m *mount, st *yamux.Stream, cmd *exec.Cmd, started func()) {
	defer close(m.ready)
	var stderr limitedBuffer
	cmd.Stderr = io.MultiWriter(&stderr, d.cfg.Log.Writer())
	cmd.Stdout = st
	cmd.WaitDelay = time.Second // st may be stuck: rcc is away
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = d.start(cmd, &m.cmd)
	}
	if err != nil {
		m.err = fmt.Errorf("mounting %s on the server failed: %w", m.dir, err)
		st.Close()
		return
	}
	started()
	go func() { io.Copy(stdin, st); stdin.Close() }()
	go func() {
		err := cmd.Wait()
		d.logf("sshfs for %s exited: %v", m.dir, err)
		close(m.exited)
		st.Close()
	}()
	for deadline := time.Now().Add(time.Minute); ; {
		if d.root.inside("mountpoint", "-q", m.dir).Run() == nil {
			return
		}
		select {
		case <-m.exited:
			m.err = fmt.Errorf("mounting %s on the server failed:\n%s", m.dir, strings.TrimSpace(stderr.String()))
			return
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			m.err = fmt.Errorf("mounting %s on the server failed: sshfs did not answer within a minute", m.dir)
			return
		}
	}
}

// mounted waits until everything is mounted.
func (d *daemon) mounted() error {
	for _, m := range append([]*mount{d.root}, d.extras...) {
		select {
		case <-m.ready:
			if m.err != nil {
				return m.err
			}
		case <-d.finished:
			return errors.New("the session has ended")
		}
	}
	return nil
}

// limitedBuffer keeps the first 8 KiB written (sshfs' error messages).
type limitedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := 8<<10 - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
