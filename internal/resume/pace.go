package resume

import "time"

// pace limits what is under way on a transport: sent, not yet acknowledged.
// All that waits there delays what is written next, and ssh alone takes 2 MiB
// at once: on a slow link a key typed behind a command's output took seconds.
// So no more is under way than the link carries in about maxQueue besides the
// round trip. Both are measured: a fast or a long link gets all it can use.
type pace struct {
	window uint64        // how much may be under way
	rtt    time.Duration // the round trip, 0 until measured

	// All that was sent up to mark is being timed (since since, if not zero):
	// a full window, or next to nothing, which gives the round trip.
	mark  uint64
	since time.Time
	timed uint64 // how much a full window was, 0 for the round trip

	asked uint64 // what was sent when an ack was last asked for
}

const (
	maxQueue  = 200 * time.Millisecond
	minWindow = 256 << 10
	newWindow = 1 << 20 // until the link is known
	// maxUnsent is how much may wait in this process for its turn on the
	// transport, before Write blocks.
	maxUnsent = 64 << 10
	// sshTakes is about what is under way at most, however wide the window:
	// it is timed as a full one, or a link that has become slow stays unseen.
	sshTakes = 2 << 20
)

// sent: data was sent, up to sent in all, of which acked was acknowledged. It
// tells whether to ask for an ack at once. That is for a full window, which
// is timed, and before it is full: with the other side's ack delay the link
// would run dry.
func (p *pace) sent(sent, acked uint64, now time.Time) (ask bool) {
	under := sent - acked
	switch {
	case under >= min(p.window, sshTakes) && p.since.IsZero():
		p.mark, p.since, p.timed = sent, now, under
	case under < p.window/2 || sent-p.asked < p.window/4:
		return false
	}
	p.asked = sent
	return true
}

// ping: a ping is being sent. It tells whether to ask for an ack with it, to
// time the round trip.
func (p *pace) ping(sent, acked uint64, now time.Time) (ask bool) {
	if sent-acked > maxChunk || !p.since.IsZero() {
		return false
	}
	p.mark, p.since, p.timed = sent, now, 0
	return true
}

// acked: the other side has all up to acked. most is the largest window.
func (p *pace) acked(acked uint64, now time.Time, most int) {
	if p.since.IsZero() || acked < p.mark {
		return
	}
	took := max(now.Sub(p.since), time.Millisecond)
	p.since = time.Time{}
	if p.timed == 0 || p.rtt == 0 || took < p.rtt {
		p.rtt = took
	}
	if p.timed == 0 {
		return
	}
	// Less than the window says how much is too much, and not how much more would do.
	if ratio := min(float64(p.rtt+maxQueue)/float64(took), 2); ratio < 1 || p.timed >= p.window {
		p.window = min(max(uint64(float64(p.timed)*ratio), minWindow), uint64(most))
	}
}
