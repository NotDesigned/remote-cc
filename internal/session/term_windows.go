//go:build windows

package session

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// MakeRaw puts the console in raw mode with virtual terminal input (keys as
// escape sequences) and output (Claude Code's escape sequences rendered), as
// OpenSSH for Windows does.
func (stdTerminal) MakeRaw() (func(), error) {
	st, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return nil, err
	}
	out := windows.Handle(os.Stdout.Fd())
	var mode uint32
	restoreOut := func() {}
	if windows.GetConsoleMode(out, &mode) == nil {
		if windows.SetConsoleMode(out, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING|windows.DISABLE_NEWLINE_AUTO_RETURN) == nil {
			restoreOut = func() { windows.SetConsoleMode(out, mode) }
		}
	}
	return func() {
		restoreOut()
		term.Restore(int(os.Stdin.Fd()), st)
	}, nil
}

// WatchSize polls: Windows has no SIGWINCH.
func (t stdTerminal) WatchSize(stop <-chan struct{}, changed func(Size)) {
	last, _ := t.Size()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if s, ok := t.Size(); ok && s != last {
				last = s
				changed(s)
			}
		}
	}
}
