package resume

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// Random appends and drops give the same bytes as a plain slice, while the
// capacity stays within about twice the most ever queued.
func TestFifo(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for run := 0; run < 50; run++ {
		var f fifo
		var ref []byte
		limit := 1 + r.IntN(64<<10)
		most := 0
		for step := 0; step < 2000; step++ {
			if r.IntN(2) == 0 && len(ref) < limit {
				p := make([]byte, r.IntN(limit-len(ref)+1))
				for i := range p {
					p[i] = byte(r.Uint32())
				}
				f.append(p)
				ref = append(ref, p...)
				most = max(most, len(ref))
			} else {
				n := r.IntN(len(ref) + 1)
				if r.IntN(8) == 0 {
					n = len(ref) // empty it now and then
				}
				f.drop(n)
				ref = ref[n:]
			}
			if f.len() != len(ref) || !bytes.Equal(f.bytes(), ref) {
				t.Fatalf("run %d step %d: fifo has %d bytes, want %d", run, step, f.len(), len(ref))
			}
			if cap(f.b) > 2*most {
				t.Fatalf("run %d step %d: capacity %d for at most %d bytes queued", run, step, cap(f.b), most)
			}
		}
	}
}

// A fifo near its limit, dropped and refilled in small steps (a full send
// buffer on a slow link, one ack at a time), is not copied whole each time,
// whether its array has room to spare or not.
func TestFifoAmortized(t *testing.T) {
	const limit, step, steps = 8 << 20, 256 << 10, 1000
	for _, room := range []int{0, limit + step} {
		f := fifo{b: make([]byte, 0, room)}
		f.append(make([]byte, limit))
		moved := 0
		for i := 0; i < steps; i++ {
			f.drop(step)
			n, array := f.len(), &f.b[0]
			f.append(make([]byte, step))
			if &f.b[0] != array || f.off == 0 { // the queued bytes moved
				moved += n
			}
		}
		if moved > 2*steps*step {
			t.Errorf("array of %d: moved %d MiB to queue %d MiB", room, moved>>20, steps*step>>20)
		}
		if cap(f.b) > 2*limit {
			t.Errorf("array of %d: capacity %d MiB for %d MiB", room, cap(f.b)>>20, limit>>20)
		}
	}
}

// An emptied fifo keeps a small array and releases a large one.
func TestFifoRelease(t *testing.T) {
	var f fifo
	f.append(make([]byte, 100))
	f.drop(100)
	if f.b == nil || f.len() != 0 {
		t.Fatal("a small array was released")
	}
	f.append(make([]byte, fifoKeep+1))
	f.drop(10)
	if f.b == nil {
		t.Fatal("released while not empty")
	}
	f.drop(f.len())
	if f.b != nil || f.off != 0 {
		t.Fatal("a large array was kept")
	}
}
