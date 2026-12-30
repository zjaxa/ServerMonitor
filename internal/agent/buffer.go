package agent

import "sync"

type ringEntry struct {
	seq     uint64
	payload MetricPayload
}

// RingBuffer is a thread-safe fixed-capacity FIFO buffer of MetricPayload
// samples. When full, Push overwrites the oldest entry so memory stays strictly
// bounded during control-server outages.
type RingBuffer struct {
	mu      sync.Mutex
	entries []ringEntry
	head    int
	count   int
	nextSeq uint64
}

// NewRingBuffer creates a fixed-capacity RingBuffer (defaulting to
// DefaultBufferCapacity when capacity <= 0).
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultBufferCapacity
	}
	return &RingBuffer{
		entries: make([]ringEntry, capacity),
	}
}

// Cap returns the maximum number of samples the buffer can hold.
func (r *RingBuffer) Cap() int {
	return len(r.entries)
}

// Len returns the current number of buffered samples.
func (r *RingBuffer) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// Push appends a sample. If the buffer is at capacity, the oldest sample is
// overwritten.
func (r *RingBuffer) Push(p MetricPayload) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.nextSeq++
	entry := ringEntry{seq: r.nextSeq, payload: p}

	if r.count < len(r.entries) {
		idx := (r.head + r.count) % len(r.entries)
		r.entries[idx] = entry
		r.count++
		return
	}

	// Buffer full: overwrite oldest slot and advance head.
	r.entries[r.head] = entry
	r.head = (r.head + 1) % len(r.entries)
}

// Peek returns the oldest buffered sample without removing it.
func (r *RingBuffer) Peek() (MetricPayload, bool) {
	_, p, ok := r.PeekWithSeq()
	return p, ok
}

// PeekWithSeq returns the oldest buffered sample along with its monotonic
// sequence token so callers can safely Ack it after delivery even if concurrent
// pushes wrap the buffer.
func (r *RingBuffer) PeekWithSeq() (uint64, MetricPayload, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 {
		return 0, MetricPayload{}, false
	}
	e := r.entries[r.head]
	return e.seq, e.payload, true
}

// Ack removes the oldest sample only if its sequence matches seq. Returns true
// if the entry was removed.
func (r *RingBuffer) Ack(seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 || r.entries[r.head].seq != seq {
		return false
	}
	r.entries[r.head] = ringEntry{}
	r.head = (r.head + 1) % len(r.entries)
	r.count--
	return true
}

// Pop removes and returns the oldest buffered sample.
func (r *RingBuffer) Pop() (MetricPayload, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 {
		return MetricPayload{}, false
	}
	p := r.entries[r.head].payload
	r.entries[r.head] = ringEntry{}
	r.head = (r.head + 1) % len(r.entries)
	r.count--
	return p, true
}

// Drain removes and returns all buffered samples in chronological order.
func (r *RingBuffer) Drain() []MetricPayload {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 {
		return nil
	}
	out := make([]MetricPayload, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.head + i) % len(r.entries)
		out[i] = r.entries[idx].payload
		r.entries[idx] = ringEntry{}
	}
	r.head = 0
	r.count = 0
	return out
}

// Snapshot returns a copy of all buffered samples in chronological order
// without mutating the buffer.
func (r *RingBuffer) Snapshot() []MetricPayload {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 {
		return nil
	}
	out := make([]MetricPayload, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.head + i) % len(r.entries)
		out[i] = r.entries[idx].payload
	}
	return out
}

// Clear discards all buffered samples.
func (r *RingBuffer) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := 0; i < r.count; i++ {
		idx := (r.head + i) % len(r.entries)
		r.entries[idx] = ringEntry{}
	}
	r.head = 0
	r.count = 0
}
