package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Live is one line of a terminal that is rewritten while something runs, so
// that a slow command does not look stuck. Away from a terminal it is silent.
// A nil Live does nothing.
type Live struct {
	w     io.Writer
	width int
	start time.Time
	stop  chan struct{}
	ended chan struct{}

	mu   sync.Mutex
	text string
}

// liveDelay keeps what ends at once from flashing a line.
const liveDelay = 300 * time.Millisecond

// NewLive starts a line on w, or returns nil when w is not a terminal that can
// rewrite one.
func NewLive(w io.Writer) *Live {
	f, ok := w.(*os.File)
	if !ok || strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return nil
	}
	width := terminalWidth(f)
	if width <= 0 {
		return nil
	}
	return startLive(w, width, liveDelay, time.Second)
}

func startLive(w io.Writer, width int, delay, every time.Duration) *Live {
	l := &Live{w: w, width: width, start: time.Now(), stop: make(chan struct{}), ended: make(chan struct{})}
	go l.run(delay, every)
	return l
}

// Set changes the text. The seconds since the start follow it.
func (l *Live) Set(text string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.text = text
	l.mu.Unlock()
}

// Close clears the line and waits until nothing more is written. It must be
// called before the output that follows.
func (l *Live) Close() {
	if l == nil {
		return
	}
	close(l.stop)
	<-l.ended
}

func (l *Live) run(delay, every time.Duration) {
	defer close(l.ended)
	wait := time.NewTimer(delay)
	defer wait.Stop()
	drawn := false
	for {
		select {
		case <-l.stop:
			if drawn {
				fmt.Fprint(l.w, "\r\033[K")
			}
			return
		case <-wait.C:
			l.draw()
			drawn = true
			wait.Reset(every)
		}
	}
}

// draw keeps the line shorter than the terminal: one that wraps cannot be
// rewritten.
func (l *Live) draw() {
	l.mu.Lock()
	text := l.text
	l.mu.Unlock()
	tail := fmt.Sprintf("  %ds", int(time.Since(l.start).Seconds()))
	line := []rune(text)
	if room := max(l.width-1-len(tail), 0); len(line) > room {
		line = line[:room]
	}
	fmt.Fprintf(l.w, "\r\033[K%s%s", string(line), tail)
}
