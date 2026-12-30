package win32

import "sync"

// tailRing 是一个并发安全、容量固定的环形字节缓冲，只保留最新 tail 字节。
type tailRing struct {
	mu    sync.Mutex
	buf   []byte
	start int
	size  int
}

func newTailRing(capBytes int) *tailRing {
	if capBytes < 1024 {
		capBytes = 1024
	}
	return &tailRing{buf: make([]byte, capBytes)}
}

func (r *tailRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	n := len(p)
	if n >= len(r.buf) {
		copy(r.buf, p[n-len(r.buf):])
		r.size = len(r.buf)
		r.start = 0
	} else {
		end := (r.start + r.size) % len(r.buf)
		first := len(r.buf) - end
		if first > n {
			first = n
		}
		copy(r.buf[end:end+first], p[:first])
		copy(r.buf[:n-first], p[first:])
		if r.size+n > len(r.buf) {
			r.start = (r.start + (r.size + n - len(r.buf))) % len(r.buf)
			r.size = len(r.buf)
		} else {
			r.size += n
		}
	}
	r.mu.Unlock()
	return n, nil
}

func (r *tailRing) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.buf[(r.start+i)%len(r.buf)]
	}
	return string(out)
}
