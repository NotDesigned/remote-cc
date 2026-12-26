package session

import (
	"io"
	"sync"
	"time"
	"unicode/utf8"
)

// statusLine is rcc's one line on the terminal while the connection is
// down. Claude Code's interface (Ink) redraws by erasing as many lines as
// it printed last time and printing anew: a line printed below it, or a
// change of the width (lines wrap differently), leaves a copy of the old
// interface on the screen. So the status never prints a newline: it takes
// the cursor's line (below the interface, where Ink leaves the cursor),
// shorter than the width, and is erased before anything else is printed.
// It shows only once an outage has lasted showAfter: short ones leave the
// screen alone.
type statusLine struct {
	mu    sync.Mutex
	out   io.Writer
	width func() int // the terminal's width, 0 if unknown
	// plain: no terminal to draw on (pipe mode); each new message is a
	// line of its own, and nothing is erased.
	plain   bool
	printed string // plain: the last message printed

	screen io.Writer // Claude Code's output (writer)
	drew   bool      // Claude Code has printed something
	left   bool      // the terminal is the shell's again (leave)

	msg     string
	showAt  time.Time // zero: not active
	shown   bool      // on the screen now
	touched bool      // was on the screen since begin
	timer   *time.Timer
}

const statusShowAfter = time.Second

// resetTerminal undoes whatever Claude Code may have turned on in the terminal
// (its code lists these modes). Each part does nothing where that is off.
const resetTerminal = "\x1b[?2026l" + // drawing held back until the frame is whole
	"\x1b[?1016l\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l" + // the mouse
	"\x1b[?1004l\x1b[?2031l\x1b[?2004l" + // reports of focus and of the colour scheme, bracketed paste
	"\x1b7\x1b[r\x1b8" + // the scrolling region; that moves the cursor
	// The alternate screen. Leaving it puts the cursor where it was saved
	// last, also when the main screen was on: so save it. The keys of kitty's
	// protocol are set for each screen.
	"\x1b7\x1b[<u\x1b[?1049l\x1b[<u" +
	"\x1b[>4m" + // xterm's extended keys
	"\x1b[?25h\x1b[0m" // the cursor, colours

// begin starts an outage: set's messages appear from after on.
func (s *statusLine) begin(after time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Still on the screen (a quiet connection, now lost): it stays, and
	// shows the new message at once.
	s.msg, s.touched = "", s.shown
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.shown {
		after = 0
	}
	s.showAt = time.Now().Add(after)
	if after <= 0 {
		return
	}
	s.timer = time.AfterFunc(after, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.showAt.IsZero() && s.msg != "" && !s.shown {
			s.draw()
		}
	})
}

// set changes the message; it is drawn if the outage has lasted long enough.
func (s *statusLine) set(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msg = msg
	if !s.showAt.IsZero() && !time.Now().Before(s.showAt) {
		s.draw()
	}
}

func (s *statusLine) draw() {
	if s.plain {
		if s.msg != s.printed {
			io.WriteString(s.out, "rcc: "+s.msg+"\n")
			s.printed = s.msg
		}
		return
	}
	msg := "rcc: " + s.msg
	if w := s.width(); w > 0 {
		msg = truncate(msg, w-1)
	}
	io.WriteString(s.out, "\r"+msg+"\x1b[K")
	s.shown, s.touched = true, true
}

// stop ends the outage and erases the status; s.mu is held.
func (s *statusLine) stop() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.showAt = time.Time{}
	s.clear()
}

// clear erases the status if it is on the screen; s.mu is held.
func (s *statusLine) clear() {
	if s.shown {
		io.WriteString(s.out, "\r\x1b[K")
		s.shown = false
	}
}

// end ends the outage, erasing the status. It reports whether the status
// was ever on the screen (the line it took may have held part of the
// interface: time for a redraw).
func (s *statusLine) end() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	return s.touched
}

// leave gives back the terminal when the session is over without Claude Code
// having put it right: it is gone, or out of reach. What it printed before
// that and still arrives is dropped.
func (s *statusLine) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
}

// reset is leave; s.mu is held.
func (s *statusLine) reset() {
	s.stop()
	if s.plain || s.left {
		return
	}
	s.left = true
	if s.drew {
		io.WriteString(s.screen, resetTerminal)
	}
}

// final prints a last message on its own line: the session is over.
func (s *statusLine) final(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
	if s.plain {
		io.WriteString(s.out, "rcc: "+msg+"\n")
		return
	}
	io.WriteString(s.out, "\r\nrcc: "+msg+"\r\n")
}

// writer returns w (the terminal output) behind the status: the status is
// erased before anything is printed.
func (s *statusLine) writer(w io.Writer) io.Writer {
	s.screen = w
	return statusWriter{s}
}

type statusWriter struct{ s *statusLine }

func (sw statusWriter) Write(p []byte) (int, error) {
	s := sw.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.left {
		return len(p), nil
	}
	s.clear()
	s.drew = true
	return s.screen.Write(p)
}

// truncate cuts s to at most n characters (status messages are ASCII and
// the odd "…").
func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
