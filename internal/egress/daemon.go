//go:build linux

package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The defaults for Options (rcc-egress's flags start from them too;
// deploy/compose.egress.yml repeats the node limits).
const (
	DefaultRefresh     = 5 * time.Minute
	DefaultMaxRuntimes = 64
	DefaultMaxPerUser  = 8
)

// Options configure the daemon.
type Options struct {
	RCBURL       string        // remote-claude-browser origin
	Token        string        // host token (rcch_…), approved by a workbench administrator
	StateDir     string        // per-runtime Mihomo dirs
	UsersDir     string        // <UsersDir>/<user>/egress.sock, one directory per remote-cc user
	Mihomo       string        // Mihomo binary
	BootstrapDNS string        // resolves node hostnames; default 1.1.1.1
	RefreshEvery time.Duration // re-check running nodes with RCB; 0 = DefaultRefresh
	MaxRuntimes  int           // namespaces (each with a Mihomo) at once; <= 0 = DefaultMaxRuntimes
	MaxPerUser   int           // of them per remote-cc user; <= 0 = DefaultMaxPerUser
	Run          Runner        // default: exec
	Spawn        Spawner       // starts Mihomo in a namespace; default: ip netns exec
	HTTP         *http.Client

	scanEvery time.Duration // how often users' sockets are checked; tests change it
	netnsDir  string        // the named namespaces ("ip netns"); tests change it
}

// deniedLimit is how many refresh rounds in a row remote-claude-browser may
// reject the host token before every node stops; one is ridden out, as a
// restarting remote-claude-browser may briefly answer 401.
const deniedLimit = 2

// runtimeKey names one tenant's use of a node: each remote-cc user (the socket
// the request came in on) and remote-claude-browser user (whose grant it
// redeemed) gets a namespace and Mihomo of their own, so tenants never share
// connections, DNS cache or a revocation.
type runtimeKey struct{ user, rcbUser, node string }

// layoutSeed makes every runtime's names unique: a namespace an old session
// still holds never blocks the next runtime for the same key.
func layoutSeed(k runtimeKey, gen uint64) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", k.user, k.rcbUser, k.node, gen)
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// Daemon serves node namespaces to remote-cc sessions.
type Daemon struct {
	o Options

	mu       sync.Mutex
	runtimes map[runtimeKey]*nodeRuntime
	subnets  map[string]*nodeRuntime // every runtime holding addresses: starting, serving or stopping
	keys     map[runtimeKey]*keyLock // orders starts and stops per key
	gen      uint64
	closing  bool
	denied   int // refresh rounds in a row that got 401
	sockets  map[string]*userSocket
	failing  map[string]bool // users whose socket could not be made (logged once)
	sockSeq  uint64
}

func New(o Options) *Daemon {
	if o.RefreshEvery == 0 {
		o.RefreshEvery = DefaultRefresh
	}
	if o.scanEvery == 0 {
		o.scanEvery = 5 * time.Second
	}
	if o.netnsDir == "" {
		o.netnsDir = "/run/netns"
	}
	if o.MaxRuntimes <= 0 {
		o.MaxRuntimes = DefaultMaxRuntimes
	}
	if o.MaxPerUser <= 0 {
		o.MaxPerUser = DefaultMaxPerUser
	}
	if o.Run == nil {
		o.Run = execRunner
	}
	if o.Spawn == nil {
		o.Spawn = nsSpawn
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	return &Daemon{o: o, runtimes: map[runtimeKey]*nodeRuntime{}, subnets: map[string]*nodeRuntime{},
		keys: map[runtimeKey]*keyLock{}, sockets: map[string]*userSocket{}, failing: map[string]bool{}}
}

// Run serves until ctx ends.
func (d *Daemon) Run(ctx context.Context) error {
	if err := os.MkdirAll(d.o.StateDir, 0o700); err != nil {
		return err
	}
	if d.o.RCBURL == "" {
		return errors.New("no remote-claude-browser configured (RCC_EGRESS_RCB_URL)")
	}
	d.cleanLeftovers()
	// Apart from the scans: remote-claude-browser may be slow to answer.
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		every(ctx, d.o.RefreshEvery, func() { d.Refresh(ctx) })
	}()
	d.ScanUsers()
	every(ctx, d.o.scanEvery, d.ScanUsers)
	d.shutdown()
	<-refreshed
	return nil
}

// every calls f once per interval until ctx ends.
func every(ctx context.Context, interval time.Duration, f func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

// cleanLeftovers removes what an earlier run left: nothing uses it now, and
// /run/netns survives a container restart.
func (d *Daemon) cleanLeftovers() {
	os.RemoveAll(filepath.Join(d.o.StateDir, "nodes"))
	os.RemoveAll(filepath.Join(d.o.UsersDir, privateSockDir))
	entries, _ := os.ReadDir(d.o.netnsDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "rce-") {
			d.o.Run("ip", "netns", "del", e.Name())
		}
	}
}

// rcb calls remote-claude-browser with the host token.
func (d *Daemon) rcb(ctx context.Context, method, path string, in any) (int, []byte, error) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(d.o.RCBURL, "/")+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+d.o.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.o.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}

func rcbMessage(status int, body []byte) string {
	var e struct{ Message string }
	if json.Unmarshal(body, &e) == nil && e.Message != "" {
		return e.Message
	}
	if status == http.StatusUnauthorized {
		return "remote-claude-browser rejected this egress host (approve it again: server egress)"
	}
	return fmt.Sprintf("remote-claude-browser answered HTTP %d", status)
}

// resolve turns a request into its node and the remote-claude-browser user
// whose grant it is, by redeeming the grant with remote-claude-browser (which
// checks the user may use the node). Without a grant there is no node.
func (d *Daemon) resolve(ctx context.Context, req Request) (Node, string, error) {
	if req.Grant == "" {
		return Node{}, "", errors.New("the session has no grant from remote-claude-browser")
	}
	status, body, err := d.rcb(ctx, "POST", "/api/remote-cc/v1/egress/redeem", map[string]string{"grant": req.Grant})
	if err != nil {
		return Node{}, "", fmt.Errorf("cannot reach remote-claude-browser: %w", err)
	}
	if status != http.StatusOK {
		return Node{}, "", errors.New(rcbMessage(status, body))
	}
	var v struct {
		Node   Node
		UserID string `json:"userId"`
	}
	if err := json.Unmarshal(body, &v); err != nil || !validID(v.Node.ID) || len(v.Node.Proxy) == 0 {
		return Node{}, "", errors.New("unexpected answer from remote-claude-browser")
	}
	if v.Node.ID != req.Node {
		return Node{}, "", errors.New("the grant is for another node")
	}
	return v.Node, v.UserID, nil
}

// nodePath is where Refresh re-checks rt: only the user whose grant started
// it, so revoking one user ends just their sessions.
func nodePath(rt *nodeRuntime) string {
	p := "/api/remote-cc/v1/egress/nodes/" + url.PathEscape(rt.node.ID)
	if rt.key.rcbUser != "" {
		p += "?user=" + url.QueryEscape(rt.key.rcbUser)
	}
	return p
}

// staleReason says why a node check means rt must stop, or "" to keep it;
// anything unclear (an error page, a restart) keeps what runs. A 403 or 404
// alone may come from whatever stands in front of remote-claude-browser.
func staleReason(status int, body []byte, have Node) string {
	switch status {
	case http.StatusNotFound:
		var e struct{ Error string }
		if json.Unmarshal(body, &e) == nil && e.Error == "REMOTE_CC_NODE_GONE" {
			return "no longer granted to this host or user"
		}
	case http.StatusOK:
		var v struct{ Node Node }
		if json.Unmarshal(body, &v) != nil || len(v.Node.Proxy) == 0 {
			return ""
		}
		if !bytes.Equal(compact(v.Node.Proxy), compact(have.Proxy)) {
			return "changed (sessions restart with the new one)"
		}
	}
	return ""
}

func (d *Daemon) running() []*nodeRuntime {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*nodeRuntime, 0, len(d.runtimes))
	for _, rt := range d.runtimes {
		out = append(out, rt)
	}
	return out
}

// Refresh re-checks the running nodes with remote-claude-browser: a node
// whose configuration changed, or that is no longer granted to its user on
// this host, stops (its sessions lose their network until they restart).
// If the host token itself is rejected deniedLimit rounds in a row, every
// node stops: nothing may run on a revoked approval.
func (d *Daemon) Refresh(ctx context.Context) {
	running := d.running()
	type answer struct {
		status int
		body   []byte
		err    error
	}
	answers := map[string]answer{}
	unauthorized, answered := false, false
	for _, rt := range running {
		path := nodePath(rt)
		a, ok := answers[path]
		if !ok {
			a.status, a.body, a.err = d.rcb(ctx, "GET", path, nil)
			answers[path] = a
		}
		if a.err != nil {
			continue // remote-claude-browser unreachable: keep what runs
		}
		if a.status == http.StatusUnauthorized {
			unauthorized = true
			break
		}
		answered = true
		if why := staleReason(a.status, a.body, rt.node); why != "" {
			log.Printf("%s: %s; stopping it", rt, why)
			d.stop(rt)
		}
	}
	d.mu.Lock()
	if unauthorized {
		d.denied++
	} else if answered {
		d.denied = 0
	}
	denied := d.denied
	d.mu.Unlock()
	if !unauthorized {
		return
	}
	if denied < deniedLimit {
		log.Printf("remote-claude-browser rejected this egress host's token; every node stops if it does so again")
		return
	}
	all := d.running()
	log.Printf("remote-claude-browser rejected this egress host's token %d times in a row (revoked, or its owner is no longer an enabled administrator); stopping all %d nodes. Approve the host again: server egress", denied, len(all))
	for _, rt := range all {
		d.stop(rt)
	}
}

func compact(b []byte) []byte {
	var out bytes.Buffer
	if json.Compact(&out, b) != nil {
		return b
	}
	return out.Bytes()
}

// lockKey serializes starting and stopping one key's runtime, so a stale stop
// never interleaves with the start that replaces it.
func (d *Daemon) lockKey(k runtimeKey) (unlock func()) {
	d.mu.Lock()
	kl := d.keys[k]
	if kl == nil {
		kl = &keyLock{}
		d.keys[k] = kl
	}
	kl.refs++
	d.mu.Unlock()
	kl.mu.Lock()
	return func() {
		kl.mu.Unlock()
		d.mu.Lock()
		if kl.refs--; kl.refs == 0 {
			delete(d.keys, k)
		}
		d.mu.Unlock()
	}
}

func (d *Daemon) stop(rt *nodeRuntime) {
	unlock := d.lockKey(rt.key)
	defer unlock()
	d.stopHeld(rt)
}

// stopHeld stops rt; the caller holds its key. Only entries that still point
// to rt are removed, and its addresses are freed only after teardown.
func (d *Daemon) stopHeld(rt *nodeRuntime) {
	d.mu.Lock()
	if d.runtimes[rt.key] == rt {
		delete(d.runtimes, rt.key)
	}
	d.mu.Unlock()
	rt.stop()
	d.release(rt)
}

func (d *Daemon) release(rt *nodeRuntime) {
	d.mu.Lock()
	if d.subnets[rt.layout.Subnet] == rt {
		delete(d.subnets, rt.layout.Subnet)
	}
	d.mu.Unlock()
}

// userCount counts user's runtimes, including starting and stopping ones;
// the caller holds d.mu.
func (d *Daemon) userCount(user string) int {
	n := 0
	for _, rt := range d.subnets {
		if rt.key.user == user {
			n++
		}
	}
	return n
}

// assumedSession is how long a session of a remote-cc that does not hold its
// connection (0.11 and older) is taken to run, as nothing tells when it ends.
const assumedSession = 24 * time.Hour

// busy reports whether a session uses r, or may; the caller holds Daemon.mu.
func (r *nodeRuntime) busy() bool { return r.sessions > 0 || time.Now().Before(r.assumed) }

// idler reports whether r should make room before o: idle ones first, then
// the one last used longest ago. The caller holds Daemon.mu.
func (r *nodeRuntime) idler(o *nodeRuntime) bool {
	if r.busy() != o.busy() {
		return !r.busy()
	}
	return r.used.Before(o.used)
}

// leave ends one use of rt that ensure began. Unless told, the session was
// not seen to end.
func (d *Daemon) leave(rt *nodeRuntime, told bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rt.sessions--
	rt.used = time.Now()
	if !told {
		rt.assumed = rt.used.Add(assumedSession)
	}
}

// ensure starts k's runtime for n if needed and waits until it routes. The
// caller must leave what it returns.
func (d *Daemon) ensure(ctx context.Context, k runtimeKey, n Node) (*nodeRuntime, error) {
	d.makeRoom(k)
	unlock := d.lockKey(k)
	rt, err := d.acquire(k, n)
	unlock()
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := rt.wait(wctx); err != nil {
		d.leave(rt, true)
		return nil, err
	}
	return rt, nil
}

// makeRoom stops a runtime when a new one for k would pass a limit. At
// MaxPerUser that is one of the user's own, even one in use if all are: a user
// who moved between nodes must not be locked out. At MaxRuntimes it is an idle
// one of anybody's, never one in use. It runs before
// k's lock is taken, so no two key locks are ever held together.
func (d *Daemon) makeRoom(k runtimeKey) {
	d.mu.Lock()
	var victim *nodeRuntime
	own := d.userCount(k.user) >= d.o.MaxPerUser
	if d.runtimes[k] == nil && (own || len(d.subnets) >= d.o.MaxRuntimes) {
		for key, rt := range d.runtimes {
			if own && key.user != k.user || !own && rt.busy() {
				continue
			}
			if victim == nil || rt.idler(victim) {
				victim = rt
			}
		}
	}
	d.mu.Unlock()
	if victim == nil {
		return
	}
	unlock := d.lockKey(victim.key)
	defer unlock()
	d.mu.Lock()
	taken := !own && victim.busy() // by a request since
	d.mu.Unlock()
	if !taken {
		log.Printf("user %s needs a node and the limit is reached (%d per user, %d in all); stopping %s", k.user, d.o.MaxPerUser, d.o.MaxRuntimes, victim)
		d.stopHeld(victim)
	}
}

// acquire returns k's runtime for n, in use, starting one if needed; the
// caller holds k.
func (d *Daemon) acquire(k runtimeKey, n Node) (*nodeRuntime, error) {
	d.mu.Lock()
	rt := d.runtimes[k]
	d.mu.Unlock()
	if rt != nil && !bytes.Equal(compact(rt.node.Proxy), compact(n.Proxy)) {
		log.Printf("%s changed; restarting it", rt)
		d.stopHeld(rt)
		rt = nil
	}
	if rt != nil {
		d.mu.Lock()
		rt.sessions++
		rt.used = time.Now()
		d.mu.Unlock()
		return rt, nil
	}
	rt, err := d.reserve(k, n)
	if err != nil {
		return nil, err
	}
	if err := rt.start(); err != nil {
		d.release(rt)
		return nil, err
	}
	d.mu.Lock()
	d.runtimes[k] = rt
	d.mu.Unlock()
	return rt, nil
}

// reserve picks names and a subnet for a new runtime of k, within the limits.
func (d *Daemon) reserve(k runtimeKey, n Node) (*nodeRuntime, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil, errors.New("the egress host is shutting down")
	}
	if len(d.subnets) >= d.o.MaxRuntimes {
		return nil, fmt.Errorf("this egress host already runs %d node namespaces, its limit, and all are in use; try again later", len(d.subnets))
	}
	if d.userCount(k.user) >= d.o.MaxPerUser {
		return nil, fmt.Errorf("user %s already runs %d node namespaces, the limit; try again shortly", k.user, d.o.MaxPerUser)
	}
	var seed string
	var l Layout
	for {
		d.gen++
		seed = layoutSeed(k, d.gen)
		l = layoutFor(seed, 0)
		if !d.nameUsed(l) {
			break
		}
	}
	for off := 1; d.subnets[l.Subnet] != nil; off++ {
		l = layoutFor(seed, off)
	}
	rt := &nodeRuntime{key: k, node: n, layout: l, dir: filepath.Join(d.o.StateDir, "nodes", l.NS),
		run: d.o.Run, spawn: d.o.Spawn, mihomo: d.o.Mihomo, dns: d.o.BootstrapDNS,
		sessions: 1, used: time.Now(), done: make(chan struct{})}
	d.subnets[l.Subnet] = rt
	return rt, nil
}

// nameUsed reports a (vanishingly unlikely) hash collision with a live
// runtime's names; the caller holds d.mu.
func (d *Daemon) nameUsed(l Layout) bool {
	for _, rt := range d.subnets {
		if rt.layout.NS == l.NS || rt.layout.HostIf == l.HostIf {
			return true
		}
	}
	return false
}

func (d *Daemon) shutdown() {
	d.mu.Lock()
	d.closing = true
	for u, s := range d.sockets {
		s.l.Close()
		if s.inPlace() {
			os.Remove(s.path)
		}
		delete(d.sockets, u)
	}
	rts := make([]*nodeRuntime, 0, len(d.subnets))
	for _, rt := range d.subnets {
		rts = append(rts, rt)
	}
	d.mu.Unlock()
	for _, rt := range rts {
		d.stop(rt)
	}
}
