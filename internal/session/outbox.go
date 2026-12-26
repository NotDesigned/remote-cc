package session

import (
	"encoding/json"
	"slices"
	"sync"

	"remote-cc/internal/proto"
)

// outbox sends frames on the terminal stream, in order, without holding up
// the one who has them. A write to the stream waits while the link has no
// room, during an outage until the next connection. Neither the main loop,
// which makes that connection, nor the reader of the keyboard, which looks
// for a Ctrl-C, may wait there. Its queue has no limit: what a person types
// and a few control frames do not fill it (forwardStdin, which may read a
// file, does wait).
type outbox struct {
	mu    sync.Mutex
	queue []proto.Frame
	more  chan struct{}
	done  chan struct{} // closed: nothing is sent any more
}

// newOutbox sends to pc, once opened is closed, until stop is.
func newOutbox(pc *proto.Conn, opened, stop <-chan struct{}) *outbox {
	o := &outbox{more: make(chan struct{}, 1), done: make(chan struct{})}
	go func() {
		defer close(o.done)
		<-opened
		for {
			select {
			case <-stop:
				return
			case <-o.more:
			}
			o.mu.Lock()
			q := o.queue
			o.queue = nil
			o.mu.Unlock()
			for _, f := range q {
				if pc.Write(f.Type, f.Payload) != nil {
					return
				}
			}
		}
	}()
	return o
}

// send queues a frame with a copy of p, unless the session is over.
func (o *outbox) send(t proto.FrameType, p []byte) bool {
	select {
	case <-o.done:
		return false
	default:
	}
	o.mu.Lock()
	o.queue = append(o.queue, proto.Frame{Type: t, Payload: slices.Clone(p)})
	o.mu.Unlock()
	select {
	case o.more <- struct{}{}:
	default:
	}
	return true
}

func (o *outbox) sendJSON(t proto.FrameType, v any) {
	if b, err := json.Marshal(v); err == nil {
		o.send(t, b)
	}
}
