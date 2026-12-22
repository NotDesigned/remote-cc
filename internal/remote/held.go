package remote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remote-cc/internal/procjob"
)

// factsEnd ends the facts of a held probe (FactsHeld).
const factsEnd = "rcc-facts-end"

// heldLoader runs the script sent as one base64 line on stdin (gzipped
// after a "z"), once the facts are out; the rest of stdin is the script's
// (sh's read takes no more than that line). No line (rcc gave up): nothing
// more runs.
const heldLoader = `IFS= read -r rcc_s || exit 0
case $rcc_s in
z*) eval "$(printf %s "${rcc_s#z}" | base64 -d | gzip -dc)" ;;
*) eval "$(printf %s "$rcc_s" | base64 -d)" ;;
esac`

// FactsHeld is Facts on an ssh session that then waits for the next script
// (Held.Start). The script that follows the facts, such as a session start,
// skips a new ssh channel (two round trips) or, without multiplexing
// (Windows), a new ssh connection.
//
// A shared ssh connection can be up but dead (its network went away while
// this computer slept, or with a Wi-Fi switch): ssh would wait for it until
// it gives up on it (about 50 s) and then fail. So through a shared
// connection, the facts must come within masterWait; otherwise the shared
// connection is retired (another session riding it, if only stalled, goes
// on) and the probe runs again on a new one.
func (c *Conn) FactsHeld(script string) (map[string]string, *Held, error) {
	if c.masterUp {
		f, h, err := c.factsHeld(script, masterWait)
		if !errors.Is(err, errMasterSlow) {
			return f, h, err
		}
		c.Logf("the shared ssh connection did not answer within %v; connecting afresh", masterWait)
		c.RetireMaster()
	}
	return c.factsHeld(script, 0)
}

// Hold opens an ssh session that waits for a script (Held.Start).
func (c *Conn) Hold() (*Held, error) {
	_, h, err := c.factsHeld("", 0)
	return h, err
}

// masterWait is how long a shared ssh connection has to answer the probe.
// Through a live one the probe takes a few round trips.
var masterWait = 4 * time.Second

var errMasterSlow = errors.New("the shared ssh connection did not answer")

func (c *Conn) factsHeld(script string, wait time.Duration) (map[string]string, *Held, error) {
	cmd := c.Script(false, nil, script+"\necho "+factsEnd+"\n"+heldLoader)
	var errBuf bytes.Buffer
	sw := &switchWriter{w: io.MultiWriter(os.Stderr, &errBuf)}
	cmd.Stderr = sw
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	procjob.TrackProcess(cmd.Process.Pid)
	h := &Held{p: newPipe(cmd, bufio.NewReader(out), in), stderr: sw}
	var slow atomic.Bool
	if wait > 0 {
		t := time.AfterFunc(wait, func() {
			slow.Store(true)
			cmd.Process.Kill()
			// ssh handed its stdout to the shared connection's process,
			// which keeps it open: stop reading here.
			out.Close()
		})
		defer t.Stop()
	}
	var facts bytes.Buffer
	for {
		line, rerr := h.p.r.ReadString('\n')
		if strings.TrimRight(line, "\r\n") == factsEnd {
			break
		}
		facts.WriteString(line)
		if rerr != nil {
			h.p.Close()
			if slow.Load() {
				sw.set(io.Discard)
				return nil, nil, errMasterSlow
			}
			<-h.p.done
			err := h.p.err
			if err == nil {
				err = errors.New("the server closed the connection")
			}
			sw.set(io.Discard)
			return nil, nil, fmt.Errorf("ssh %s failed: %w%s", c.T.Dest, err, hint(errBuf.String()))
		}
	}
	f := ParseFacts(facts.Bytes())
	h.gzip = f["bin_gzip"] != ""
	return f, h, nil
}

// Held is an ssh session waiting for its next script (FactsHeld).
type Held struct {
	p      *Pipe
	stderr *switchWriter
	once   sync.Once
	gzip   bool // the server has gzip (fact bin_gzip)
}

// Start runs script on the held session; its stdio is then the returned
// pipe, its stderr goes to stderr. A Held starts one script.
func (h *Held) Start(script string, stderr io.Writer) (*Pipe, error) {
	err := errors.New("remote: held session already used")
	h.once.Do(func() {
		h.stderr.set(stderr)
		line := Base64(script)
		if h.gzip && len(script) > 4<<10 { // a session start: about a third
			line = "z" + gzipBase64(script)
		}
		_, err = io.WriteString(h.p.in, line+"\n")
	})
	if err != nil {
		return nil, err
	}
	return h.p, nil
}

// Close ends the held session if no script was started.
func (h *Held) Close() {
	h.once.Do(func() { h.p.Close() })
}

// StartPipe starts cmd (an ssh command) with its stdio as the returned
// pipe; closing the pipe ends it.
func StartPipe(cmd *exec.Cmd, stderr io.Writer) (*Pipe, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	procjob.TrackProcess(cmd.Process.Pid)
	return newPipe(cmd, out, in), nil
}

// Pipe is a running command's stdout and stdin.
type Pipe struct {
	r    *bufio.Reader
	in   io.WriteCloser
	cmd  *exec.Cmd
	done chan struct{} // closed when the command has ended
	err  error         // its Wait error, once done
	once sync.Once
}

func newPipe(cmd *exec.Cmd, out io.Reader, in io.WriteCloser) *Pipe {
	br, ok := out.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(out, 64<<10)
	}
	p := &Pipe{r: br, in: in, cmd: cmd, done: make(chan struct{})}
	go func() {
		// What matters is that the command ended (a transport that
		// ended); output still unread then may be lost.
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p
}

func (p *Pipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *Pipe) Write(b []byte) (int, error) { return p.in.Write(b) }

// Wait waits up to limit until the command has ended and all of its stderr
// has been written, and tells whether it has.
func (p *Pipe) Wait(limit time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(limit):
		return false
	}
}

// Close closes stdin; the command gets a second to end before it is killed.
func (p *Pipe) Close() error {
	p.once.Do(func() {
		p.in.Close()
		// Not waited for: the resumable stream closes its transport
		// while it holds its lock.
		go func() {
			select {
			case <-p.done:
			case <-time.After(time.Second):
				p.cmd.Process.Kill()
			}
		}()
	})
	return nil
}

// switchWriter is a writer whose destination can change.
type switchWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *switchWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.w.Write(p)
	return len(p), nil
}

func (s *switchWriter) set(w io.Writer) {
	s.mu.Lock()
	s.w = w
	s.mu.Unlock()
}
