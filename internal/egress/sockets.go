//go:build linux

package egress

// The users' side of the egress host: one socket per remote-cc user, in that
// user's own directory, and the exchange on it. A session sends one JSON
// Request line; the daemon answers one JSON Reply line, with the node's
// namespace as a file descriptor (SCM_RIGHTS) when OK. Sessions of any
// remote-cc version talk to the egress host of any other, so the exchange
// may only grow by fields that older peers can ignore: never rename, retype
// or remove one.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// socketName is each user's socket inside their directory.
const socketName = "egress.sock"

// Request asks for a node's namespace with the session's grant from
// remote-claude-browser. The reply carries the namespace as a file
// descriptor (SCM_RIGHTS) when OK. Holds says that the session keeps the
// connection open for as long as it uses the namespace.
type Request struct {
	Node  string `json:"node"`
	Grant string `json:"grant,omitempty"`
	Holds bool   `json:"holds,omitempty"`
}
type Reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Node  string `json:"node,omitempty"`
	Name  string `json:"name,omitempty"`
	DNS   string `json:"dns,omitempty"`
}

// maxRequests is how many of a user's requests are served at once; more wait
// in their socket's queue.
const maxRequests = 16

// privateSockDir, inside UsersDir and never a user's, is where sockets are
// made before they move into a user's directory.
const privateSockDir = ".sockets"

// userSocket is the listener in one user's directory, and which file it is,
// so a socket the user removed or replaced is made again.
type userSocket struct {
	l        *net.UnixListener
	path     string
	dev, ino uint64
}

// inPlace reports whether path is still this listener's socket.
func (s *userSocket) inPlace() bool {
	fi, err := os.Lstat(s.path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && uint64(st.Dev) == s.dev && uint64(st.Ino) == s.ino
}

var userName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// ScanUsers keeps a socket at <UsersDir>/<user>/egress.sock for every user
// directory, re-making one the user removed or replaced. A user whose
// directory is gone was removed: their namespaces stop.
func (d *Daemon) ScanUsers() {
	entries, err := os.ReadDir(d.o.UsersDir)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !userName.MatchString(name) {
			continue
		}
		seen[name] = true
		d.mu.Lock()
		cur := d.sockets[name]
		d.mu.Unlock()
		if cur != nil && cur.inPlace() {
			continue
		}
		s, err := d.listen(name, filepath.Join(d.o.UsersDir, name, socketName))
		d.mu.Lock()
		if err != nil {
			if !d.failing[name] {
				log.Printf("user %s: %v", name, err)
			}
			d.failing[name] = true
			d.mu.Unlock()
			continue
		}
		delete(d.failing, name)
		old := d.sockets[name]
		d.sockets[name] = s
		d.mu.Unlock()
		if old != nil {
			old.l.Close() // never unlinks (see listen): the path is the new socket now
		}
		go d.serve(name, s.l)
	}
	d.mu.Lock()
	for u, s := range d.sockets {
		if !seen[u] {
			s.l.Close()
			delete(d.sockets, u)
		}
	}
	for u := range d.failing {
		if !seen[u] {
			delete(d.failing, u)
		}
	}
	d.mu.Unlock()
	for _, rt := range d.running() {
		if !seen[rt.key.user] {
			log.Printf("%s: the user was removed; stopping it", rt)
			d.stop(rt)
		}
	}
}

// listen makes a socket for user at path. The user may write their
// directory, so nothing there is chmod-ed or followed: the socket is bound
// and given its mode in a directory only this daemon writes, then renamed
// over path. That replaces a file or symlink at path without following it,
// and swaps an old socket for the new one with no moment between.
func (d *Daemon) listen(user, path string) (*userSocket, error) {
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory; remove it to get the egress socket", path)
	}
	dir := filepath.Join(d.o.UsersDir, privateSockDir)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	d.mu.Lock()
	d.sockSeq++
	tmp := filepath.Join(dir, fmt.Sprintf("%s.%d", user, d.sockSeq))
	d.mu.Unlock()
	os.Remove(tmp)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: tmp, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// Closing must never unlink by path: by then it names the next socket.
	l.SetUnlinkOnClose(false)
	s := &userSocket{l: l, path: path}
	err = os.Chmod(tmp, 0o600)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Lstat(tmp); err == nil {
			st := fi.Sys().(*syscall.Stat_t)
			s.dev, s.ino = uint64(st.Dev), uint64(st.Ino)
			err = os.Rename(tmp, path)
		}
	}
	if err != nil {
		l.Close()
		os.Remove(tmp)
		return nil, err
	}
	return s, nil
}

func (d *Daemon) serve(user string, l *net.UnixListener) {
	slots := make(chan struct{}, maxRequests)
	for {
		slots <- struct{}{}
		c, err := l.AcceptUnix()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			rt, holds := d.handle(user, c)
			<-slots
			if rt == nil {
				return
			}
			if holds {
				c.SetDeadline(time.Time{})
				c.Read(make([]byte, 1)) // returns when the session has ended
			}
			d.leave(rt, holds)
		}()
	}
}

// handle answers one request. It returns the runtime it handed over, which the
// caller must leave, and whether the session holds the connection.
func (d *Daemon) handle(user string, c *net.UnixConn) (*nodeRuntime, bool) {
	c.SetDeadline(time.Now().Add(40 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(c, 4096)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, false
	}
	reply := func(r Reply, fd int) {
		b, _ := json.Marshal(r)
		var oob []byte
		if fd >= 0 {
			oob = syscall.UnixRights(fd)
		}
		c.WriteMsgUnix(append(b, '\n'), oob, nil)
	}
	var req Request
	if json.Unmarshal(line, &req) != nil || !validID(req.Node) {
		reply(Reply{Error: "bad request"}, -1)
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	n, rcbUser, err := d.resolve(ctx, req)
	if err != nil {
		log.Printf("user %s, node %s: %v", user, req.Node, err)
		reply(Reply{Error: err.Error()}, -1)
		return nil, false
	}
	rt, err := d.ensure(ctx, runtimeKey{user: user, rcbUser: rcbUser, node: n.ID}, n)
	if err != nil {
		log.Printf("user %s, node %s: %v", user, req.Node, err)
		reply(Reply{Error: err.Error()}, -1)
		return nil, false
	}
	f, err := os.Open(filepath.Join(d.o.netnsDir, rt.layout.NS))
	if err != nil {
		d.leave(rt, true)
		reply(Reply{Error: "namespace unavailable"}, -1)
		return nil, false
	}
	defer f.Close()
	log.Printf("%s: session (%s)", rt, rt.node.Name)
	reply(Reply{OK: true, Node: rt.node.ID, Name: rt.node.Name, DNS: DNSAddress}, int(f.Fd()))
	return rt, req.Holds
}

// Dial asks the egress daemon at sock for a node's namespace and returns its
// file descriptor (the caller closes it). The daemon takes the namespace to be
// in use while held is open. That is a descriptor too, which programs this
// process execs or starts inherit: it closes when the last of them ends.
func Dial(sock, node, grant string, timeout time.Duration) (ns, held int, r Reply, err error) {
	fail := func(err error) (int, int, Reply, error) { return -1, -1, r, err }
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return fail(fmt.Errorf("no egress host at %s (deploy it with 'server egress'): %w", sock, err))
	}
	defer c.Close()
	uc := c.(*net.UnixConn)
	uc.SetDeadline(time.Now().Add(timeout))
	b, _ := json.Marshal(Request{Node: node, Grant: grant, Holds: true})
	if _, err := uc.Write(append(b, '\n')); err != nil {
		return fail(err)
	}
	buf, oob := make([]byte, 4096), make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := uc.ReadMsgUnix(buf, oob)
	if err != nil {
		return fail(err)
	}
	if err := json.Unmarshal(bytes.TrimSpace(buf[:n]), &r); err != nil {
		return fail(err)
	}
	if !r.OK {
		return fail(errors.New(r.Error))
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		return fail(errors.New("no namespace in the reply"))
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return fail(errors.New("no namespace in the reply"))
	}
	if held, err = inheritable(uc); err != nil {
		syscall.Close(fds[0])
		return fail(err)
	}
	return fds[0], held, r, nil
}

// inheritable is a copy of c's descriptor that programs this process execs or
// starts get too (dup clears close-on-exec).
func inheritable(c *net.UnixConn) (fd int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var dupErr error
	if err := raw.Control(func(s uintptr) { fd, dupErr = syscall.Dup(int(s)) }); err != nil {
		return -1, err
	}
	return fd, dupErr
}
