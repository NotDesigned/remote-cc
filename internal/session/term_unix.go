//go:build !windows

package session

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

func (stdTerminal) MakeRaw() (func(), error) {
	st, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return nil, err
	}
	return func() { term.Restore(int(os.Stdin.Fd()), st) }, nil
}

func (t stdTerminal) WatchSize(stop <-chan struct{}, changed func(Size)) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH)
	defer signal.Stop(sig)
	for {
		select {
		case <-stop:
			return
		case <-sig:
			if s, ok := t.Size(); ok {
				changed(s)
			}
		}
	}
}
