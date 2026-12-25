package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MasterPersist is how long the shared ssh connection stays up after its
// last use, so the next rcc (session or command) skips the ssh handshake.
const MasterPersist = 10 * time.Minute

// controlPath is the shared connection's socket for t, in a private
// directory under the user cache. A socket left by a master that died is
// removed first: ssh would otherwise not multiplex at all.
func controlPath(t Target) (p string, up bool) {
	p = controlPathName(t)
	if p == "" {
		return "", false
	}
	dir := filepath.Dir(p)
	if os.MkdirAll(dir, 0o700) != nil {
		return "", false
	}
	os.Chmod(dir, 0o700)
	if _, err := os.Stat(p); err == nil {
		if controlCmd(context.Background(), t, p, "check").Run() != nil {
			os.Remove(p)
		} else {
			up = true
		}
	}
	return p, up
}

// StopMaster ends the shared connection to t, if one is up. A connection
// made before t's ssh config changed (device join again, server setup) or
// before its key was removed (device remove) would otherwise go on being
// used, with the old settings and the old authentication, for up to
// MasterPersist.
func StopMaster(t Target) {
	if runtime.GOOS == "windows" {
		return
	}
	p := controlPathName(t)
	if p == "" {
		return
	}
	if _, err := os.Stat(p); err != nil {
		return
	}
	controlCmd(context.Background(), t, p, "exit").Run()
	os.Remove(p)
}

// controlCmd asks the shared connection whose socket is path to do op (ssh
// -O: check, exit, stop).
func controlCmd(ctx context.Context, t Target, path, op string) *exec.Cmd {
	args := append(append([]string{}, t.Args...), "-o", "ControlPath="+path, "-O", op, t.Dest)
	return exec.CommandContext(ctx, t.sshBin(), args...)
}

// controlPathName is where t's shared connection's socket goes ("" if no
// usable path). The name hashes the ssh binary with its default applied, so
// that StopMaster finds the socket of a Conn opened with the same Target.
func controlPathName(t Target) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(append([]string{t.sshBin(), t.Dest}, t.Args...), "\x00")))
	p := filepath.Join(dir, "rcc", "cm", hex.EncodeToString(sum[:8]))
	if len(p) > 100 { // unix socket paths are limited to 104-108 bytes
		return ""
	}
	return p
}

// masterWait is how long a shared ssh connection has to answer the first
// thing sent over it. A live one takes a few round trips.
var masterWait = 4 * time.Second

// proveMaster has the shared ssh connection found at Open answer before the
// first ssh call goes over it. It can be up but dead (its network went away
// while this computer slept, or with a Wi-Fi switch): ssh would wait for it
// until it gives up on it (about 50 s) and then fail. If nothing comes
// within masterWait, it is retired (another session riding it, if only
// stalled, goes on), and the call makes a new one.
func (c *Conn) proveMaster() {
	if !c.unproven {
		return
	}
	c.unproven = false
	ctx, cancel := context.WithTimeout(context.Background(), masterWait)
	defer cancel()
	// Any answer will do, also that this command is refused.
	exec.CommandContext(ctx, c.T.SSH, append(c.args(false, []string{"-o", "BatchMode=yes"}), c.T.Dest, "true")...).Run()
	if ctx.Err() != nil {
		c.retireDead()
	}
}

func (c *Conn) retireDead() {
	c.Logf("the shared ssh connection did not answer within %v; connecting afresh", masterWait)
	c.RetireMaster()
}

// DropMaster ends this Conn's shared ssh connection, if one is up. Once a
// session's connection has been lost, the shared one is most likely dead
// too, and new ssh calls through it would hang until ssh notices (about
// 50s); without it they connect afresh (and become the new shared one).
func (c *Conn) DropMaster() { c.endMaster("exit") }

// RetireMaster keeps this Conn's shared ssh connection, if one is up, from
// carrying new ssh calls, without ending those it carries: after a while
// of silence it may be dead, or only stalled by a lossy link. New ssh calls
// connect afresh (and become the new shared one); the old one ends once its
// last session does. The master answers this locally; it removes its
// socket.
func (c *Conn) RetireMaster() { c.endMaster("stop") }

// endMaster sends op (exit: end the shared connection and the sessions
// riding it; stop: accept no new ones) to this Conn's shared connection, if
// one is up. Whatever became of it, new ssh calls make a new one.
func (c *Conn) endMaster(op string) {
	if c.ctl == "" {
		return
	}
	if _, err := os.Stat(c.ctl); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	controlCmd(ctx, c.T, c.ctl, op).Run()
	os.Remove(c.ctl)
	c.unproven = false
}
