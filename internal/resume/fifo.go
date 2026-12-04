package resume

// fifo is a byte queue: bytes are appended at the end and dropped from the
// front, and a drop only moves an offset. When an append finds no room at
// the end, the queued bytes move to the front of the same array if the
// dropped prefix is at least as large as they are, else to a new array of
// twice the size they need. Either way each byte moves about once on
// average (a buffer near its limit on a slow link is not copied whole on
// every ack), and a fifo that never holds more than n bytes never has much
// more than 2n of capacity. Not safe for concurrent use: Conn's fifos are
// used under c.mu.
type fifo struct {
	b   []byte // b[off:] are the queued bytes
	off int
}

// fifoKeep: an emptied fifo keeps an array up to this size for reuse and
// releases a larger one.
const fifoKeep = 1 << 20

func (f *fifo) len() int { return len(f.b) - f.off }

// bytes returns the queued bytes; valid until the next append or drop.
func (f *fifo) bytes() []byte { return f.b[f.off:] }

func (f *fifo) append(p []byte) {
	if len(f.b)+len(p) > cap(f.b) {
		n := f.len()
		if f.off >= n && n+len(p) <= cap(f.b) {
			f.b = f.b[:copy(f.b, f.b[f.off:])]
		} else {
			b := make([]byte, n, 2*(n+len(p)))
			copy(b, f.b[f.off:])
			f.b = b
		}
		f.off = 0
	}
	f.b = append(f.b, p...)
}

// drop removes the first n queued bytes (n <= f.len()).
func (f *fifo) drop(n int) {
	f.off += n
	if f.off == len(f.b) {
		f.b, f.off = f.b[:0], 0
		if cap(f.b) > fifoKeep {
			f.b = nil
		}
	}
}
