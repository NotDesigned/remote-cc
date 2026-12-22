// Package proto defines the framed wire protocol spoken between rcc-shim (on
// machine B, the server) and the rcc agent (on machine A, the user's
// computer). rcc-shim connects to the session daemon's command socket
// (RUN/s); the daemon relays each connection to rcc as a yamux stream of its
// own (internal/session), where the agent answers it. With `serve`, a debug
// command, the agent listens on its own instead, and any socket that reaches
// it will do (RCC_SOCK).
//
// Each frame is: type (1 byte) | length (4 bytes, big endian) | payload.
// One connection carries exactly one command. internal/session's terminal
// stream uses the same framing (Conn) with frame types of its own.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

type FrameType byte

const (
	// shim -> agent
	TStart    FrameType = 1 // JSON Start
	TStdin    FrameType = 2 // raw bytes
	TStdinEOF FrameType = 3 // empty
	TSignal   FrameType = 4 // JSON Signal

	// agent -> shim
	TStdout FrameType = 16 // raw bytes
	TStderr FrameType = 17 // raw bytes
	TExit   FrameType = 18 // JSON Exit
	TError  FrameType = 19 // UTF-8 message; agent could not run the command
)

const MaxPayload = 1 << 20

// Version is bumped on incompatible protocol changes.
const Version = 1

type Start struct {
	Version int               `json:"v"`
	Token   string            `json:"token"`
	Cmd     string            `json:"cmd"`
	Cwd     string            `json:"cwd"` // in B's path form
	Env     map[string]string `json:"env,omitempty"`
	// CaptureCwd asks the agent to set $RCC_CWD_FILE to a temp file and
	// return its trimmed contents in Exit.Cwd.
	CaptureCwd bool `json:"captureCwd,omitempty"`
	// Argv, when set, runs that program directly instead of Cmd. Only
	// ["git", …]: Claude Code's own git calls on the project (see shim.Git),
	// and ["rg", …]: its searches of the project (see shim.Rg).
	Argv []string `json:"argv,omitempty"`
	// Paths are the indexes in Argv[1:] of the arguments that are file
	// paths (rg only; mapped to the local form on Windows).
	Paths []int `json:"paths,omitempty"`
	// ServerPaths are paths on B that Cmd names ("~/…": in A's home). If the
	// command fails, Exit.Missing tells which of them A does not have.
	ServerPaths []string `json:"serverPaths,omitempty"`
	// RmGuard is Claude Code's own check before rm, which Cmd expects at
	// $RCC_RM_GUARD/rm.
	RmGuard *RmGuard `json:"rmGuard,omitempty"`
}

// RmGuard is a script that Claude Code puts before rm on PATH.
type RmGuard struct {
	ID     string `json:"id"`               // a hash, in hex
	Script string `json:"script,omitempty"` // until Exit.RmGuardSettled
	Home   string `json:"home"`             // B's home, which the script names
}

// RgMissing is the agent's error when an rg Argv cannot run because the
// user's computer has no rg; the shim then searches on B.
const RgMissing = "rg is not installed on the user's computer"

// Signal names are portable ("INT", "TERM", "HUP", "KILL").
type Signal struct {
	Name string `json:"name"`
}

type Exit struct {
	Code    int      `json:"code"`
	Signal  string   `json:"signal,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
	Missing []string `json:"missing,omitempty"` // of Start.ServerPaths
	// RmGuardSettled: the agent keeps Start.RmGuard's script, or never uses it.
	RmGuardSettled bool `json:"rmGuardSettled,omitempty"`
}

type Frame struct {
	Type    FrameType
	Payload []byte
}

// Conn wraps a stream with concurrency-safe frame writes.
type Conn struct {
	rw io.ReadWriter
	mu sync.Mutex
}

func NewConn(rw io.ReadWriter) *Conn { return &Conn{rw: rw} }

func (c *Conn) Write(t FrameType, p []byte) error {
	if len(p) > MaxPayload {
		return fmt.Errorf("frame too large: %d", len(p))
	}
	// One Write per frame: on a multiplexed stream each Write is a packet
	// of its own, and a lone 5-byte header costs a round trip on links
	// that delay small packets (Nagle).
	b := make([]byte, 5+len(p))
	b[0] = byte(t)
	binary.BigEndian.PutUint32(b[1:5], uint32(len(p)))
	copy(b[5:], p)
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.rw.Write(b)
	return err
}

func (c *Conn) WriteJSON(t FrameType, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(t, b)
}

// Read is not safe for concurrent use; one reader goroutine per Conn.
func (c *Conn) Read() (Frame, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(c.rw, hdr[:]); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxPayload {
		return Frame{}, errors.New("frame too large")
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.rw, p); err != nil {
		return Frame{}, err
	}
	return Frame{Type: FrameType(hdr[0]), Payload: p}, nil
}

// ChunkWriter turns an io.Writer stream into frames of type t.
type ChunkWriter struct {
	C *Conn
	T FrameType
}

func (w ChunkWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		n := len(p)
		if n > 64<<10 {
			n = 64 << 10
		}
		if err := w.C.Write(w.T, p[:n]); err != nil {
			return total - len(p), err
		}
		p = p[n:]
	}
	return total, nil
}

// Input feeds a program's stdin from a queue, so that a program that does not
// read it holds up neither the frames behind the input (signals) nor the news
// that the connection ended. One goroutine uses it.
type Input struct {
	queue  chan []byte
	closed bool
}

// inputQueue is how many frames may wait (up to 64 KiB each); then Write
// blocks, and the sender is held back as by the pipe itself.
const inputQueue = 256

// NewInput writes to w, and closes it after Close.
func NewInput(w io.WriteCloser) *Input {
	in := &Input{queue: make(chan []byte, inputQueue)}
	go func() {
		defer w.Close()
		var err error
		for p := range in.queue {
			if err == nil { // else the program no longer reads: drop the rest
				_, err = w.Write(p)
			}
		}
	}()
	return in
}

func (in *Input) Write(p []byte) {
	if !in.closed {
		in.queue <- p
	}
}

// Close ends the input after what is queued.
func (in *Input) Close() {
	if !in.closed {
		in.closed = true
		close(in.queue)
	}
}
