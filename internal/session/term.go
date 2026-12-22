package session

import (
	"os"

	"golang.org/x/term"
)

type stdTerminal struct{}

// StdTerminal is this process's terminal (console on Windows), or nil when
// stdin or stdout is not one. MakeRaw and WatchSize differ per system
// (term_unix.go, term_windows.go).
func StdTerminal() Terminal {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return nil
	}
	return stdTerminal{}
}

func (stdTerminal) Size() (Size, bool) {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return Size{}, false
	}
	return Size{Rows: uint16(h), Cols: uint16(w)}, true
}
