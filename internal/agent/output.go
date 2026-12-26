package agent

import (
	"io"
	"os"
	"time"
)

// output carries what a command prints to the shim. The agent reads the pipes
// itself: os/exec would wait only a moment after the command has ended, and
// what a slow link had not taken by then would be lost.
type output struct {
	chunks chan chunk
	pipes  int           // pipes whose end has not come yet
	over   chan struct{} // closed: nobody takes chunks any more
}

type chunk struct {
	to  io.Writer
	p   []byte
	end bool // of the pipe
}

func newOutput() *output {
	return &output{chunks: make(chan chunk), over: make(chan struct{})}
}

// pipe returns a file for the command to print to; what comes out goes to w.
func (o *output) pipe(w io.Writer) (*os.File, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	o.pipes++
	go o.read(pr, w)
	return pw, nil
}

func (o *output) read(r *os.File, w io.Writer) {
	defer r.Close()
	// Two in turn: send takes a chunk only once it is done with the last one.
	var bufs [2][32 << 10]byte
	for i := 0; ; i ^= 1 {
		n, err := r.Read(bufs[i][:])
		select {
		case o.chunks <- chunk{w, bufs[i][:n], err != nil}:
		case <-o.over:
			// The rest is a background job's, and goes nowhere. It is still
			// read: a pipe closed here would end the job when it next prints.
		}
		if err != nil {
			return
		}
	}
}

// pipeMax is the most a pipe holds (on Linux 64 KiB, unless a program asks for
// more).
const pipeMax = 1 << 20

// send passes on what the command prints until it has ended (exited) and all
// of it is out, however long the link takes for that. A background job may
// hold the pipes open, silent or printing: the command's own output is out
// once a pipe was found empty, or has given as much as it can hold. What it
// started without waiting for (a tee) gets a second more.
func (o *output) send(exited <-chan struct{}) {
	wait, left := time.Second, o.pipes*pipeMax
	ended := false
	for o.pipes > 0 && left > 0 {
		var limit <-chan time.Time
		if ended {
			limit = time.After(wait)
		}
		began := time.Now()
		select {
		case c := <-o.chunks:
			if ended {
				wait -= time.Since(began)
				left -= len(c.p)
			}
			c.to.Write(c.p) // an error: the shim is gone, and the command with it
			if c.end {
				o.pipes--
			}
		case <-exited:
			ended, exited = true, nil
		case <-limit:
			return
		}
	}
}
