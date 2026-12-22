// Package rcb links remote-cc on this machine to a remote-claude-browser
// workbench: it reads the user's browser profiles (Claude account, proxy
// node, exit, time zone) with a client token, so a session can run as that
// profile's Claude identity through that profile's node.
package rcb

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"remote-cc/internal/atomicfile"
	"remote-cc/internal/remote"
)

// Link is what `rcb login` stores on this machine.
type Link struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Exit is a profile's last checked exit.
type Exit struct {
	IP        string `json:"ip"`
	City      string `json:"city"`
	Country   string `json:"country"`
	TimeZone  string `json:"timeZone"`
	CheckedAt int64  `json:"checkedAt"`
}

// Node is the proxy node a profile is bound to.
type Node struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Profile is one browser profile as the workbench reports it to remote-cc.
type Profile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Email       string `json:"email"`
	SignedIn    bool   `json:"signedIn"`
	Unavailable bool   `json:"unavailable"`
	Node        *Node  `json:"node"`
	Exit        *Exit  `json:"exit"`
}

// Label names the profile for messages.
func (p Profile) Label() string {
	if p.Email != "" && p.Email != p.Name {
		return fmt.Sprintf("%s (%s)", p.Name, p.Email)
	}
	return p.Name
}

// Account is the remote-cc account (Claude config dir) of this profile.
func (p Profile) Account() string { return "rcb-" + p.ID }

// Usable reports why a session cannot run as this profile, or nil.
func (p Profile) Usable() error {
	switch {
	case p.Unavailable:
		return fmt.Errorf("profile %s: the Claude site rejected this account", p.Label())
	case p.Node == nil:
		return fmt.Errorf("profile %s has no proxy node; choose one in the workbench (⋯ → 设置出口)", p.Label())
	}
	return nil
}

func linkPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "rcc", "rcb.json"), nil
}

// NotLinked: rcb login has not been run on this computer.
func NotLinked() error {
	return fmt.Errorf("this computer is not linked to remote-claude-browser; run: %s rcb login URL", remote.Prog)
}

// Load reads the stored link.
func Load() (Link, error) {
	p, err := linkPath()
	if err != nil {
		return Link{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Link{}, NotLinked()
	}
	if err != nil {
		return Link{}, err
	}
	var l Link
	if err := json.Unmarshal(b, &l); err != nil || l.URL == "" || l.Token == "" {
		return Link{}, fmt.Errorf("%s is damaged; run: %s rcb login URL", p, remote.Prog)
	}
	if _, err := NormalizeURL(l.URL); err != nil {
		return Link{}, fmt.Errorf("%w; run: %s rcb login https://…", err, remote.Prog)
	}
	return l, nil
}

// Save stores the link, readable only by this user.
func Save(l Link) error {
	p, err := linkPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(l, "", "  ")
	unlock, err := atomicfile.Lock(p)
	if err != nil {
		return err
	}
	defer unlock()
	return atomicfile.Write(p, append(b, '\n'), 0o600)
}

// Remove deletes the stored link.
func Remove() error {
	p, err := linkPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// NormalizeURL checks and trims a workbench address.
func NormalizeURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("give the remote-claude-browser address, e.g. https://browser.example.com")
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return "", fmt.Errorf("%s: plain http would send your remote-claude-browser token unencrypted; use https:// (http:// is accepted only for localhost)", u.Redacted())
	}
	u.Path, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/"), "", ""
	return u.String(), nil
}

// loopback reports whether host is this machine (localhost, 127.0.0.0/8, ::1).
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: noDowngrade}

// noDowngrade refuses a redirect that would carry the token over plain http.
func noDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" && !loopback(req.URL.Hostname()) {
		return fmt.Errorf("refusing a redirect to %s: plain http would send the token unencrypted", req.URL.Redacted())
	}
	return nil
}

// Profiles lists the profiles the link's user owns. `rcb login` relies on it
// to tell a workbench from any other server, so it is stricter than call:
// only a 200 with a JSON body is an answer, and a refusal never shows the
// server's own message.
func Profiles(l Link) ([]Profile, error) {
	var body json.RawMessage
	status, err := call(l.URL, l.Token, "GET", "/api/remote-cc/v1/profiles", nil, &body)
	switch {
	case status == http.StatusUnauthorized:
		return nil, fmt.Errorf("remote-claude-browser rejected the token (revoked, or its user is disabled); run: %s rcb login URL", remote.Prog)
	case status != 0 && status != http.StatusOK:
		return nil, fmt.Errorf("remote-claude-browser answered HTTP %d", status)
	case err != nil: // unreachable, or a 200 that is no JSON
		return nil, err
	}
	var v struct{ Profiles []Profile }
	if err := json.Unmarshal(body, &v); err != nil { // also an empty body
		return nil, errUnexpected(l.URL)
	}
	return v.Profiles, nil
}

// Find picks one profile: by id, Claude email or name (case-insensitive for
// email and name), by its number in `rcb profiles` (from 1), or by any part
// of its id, name or email that no other profile has. An ambiguous or
// unknown selector lists the candidates.
func Find(ps []Profile, sel string) (Profile, error) {
	sel = strings.TrimSpace(sel)
	for _, p := range ps {
		if p.ID == sel {
			return p, nil
		}
	}
	match := func(f func(Profile) string) []Profile {
		var out []Profile
		for _, p := range ps {
			if v := f(p); v != "" && strings.EqualFold(v, sel) {
				out = append(out, p)
			}
		}
		return out
	}
	for _, f := range []func(Profile) string{
		func(p Profile) string { return p.Email },
		func(p Profile) string { return p.Name },
	} {
		switch m := match(f); len(m) {
		case 0:
			continue
		case 1:
			return m[0], nil
		default:
			return Profile{}, &AmbiguousError{Sel: sel, Candidates: m}
		}
	}
	// The number `rcb profiles` shows.
	if n, err := strconv.Atoi(sel); err == nil && n >= 1 && n <= len(ps) {
		return ps[n-1], nil
	}
	// Any part of the ID, name or email, if only one profile has it.
	if sel != "" {
		var m []Profile
		low := strings.ToLower(sel)
		for _, p := range ps {
			if strings.Contains(strings.ToLower(p.ID+"\x00"+p.Name+"\x00"+p.Email), low) {
				m = append(m, p)
			}
		}
		switch len(m) {
		case 1:
			return m[0], nil
		case 0:
		default:
			return Profile{}, &AmbiguousError{Sel: sel, Candidates: m}
		}
	}
	return Profile{}, fmt.Errorf("no profile %q; yours are:\n%s", sel, List(ps))
}

// List numbers profiles, one per line, for a choice among them.
func List(ps []Profile) string {
	var b strings.Builder
	for i, p := range ps {
		node := "no node"
		if p.Node != nil {
			node = p.Node.Name
		}
		fmt.Fprintf(&b, "  %d) %s  %s  [%s]\n", i+1, p.ID, p.Label(), node)
	}
	return strings.TrimRight(b.String(), "\n")
}

// AmbiguousError is a selector matching several profiles.
type AmbiguousError struct {
	Sel        string
	Candidates []Profile
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q matches several profiles; use the ID:\n%s", e.Sel, List(e.Candidates))
}
