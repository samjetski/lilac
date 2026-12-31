// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// Serialize raw subprocess output and progress, including for non-thread-safe
// writers supplied by callers/tests.
type progressOutput struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *progressOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

type operationProgress struct {
	mu      sync.Mutex
	out     io.Writer
	tty     bool
	phase   string
	label   string
	started time.Time
	changed time.Time
	stop    chan struct{}
	done    chan struct{}
}

func newProgress(out io.Writer, tty bool, label string) *operationProgress {
	p := &operationProgress{out: out, tty: tty, label: label, started: time.Now(),
		stop: make(chan struct{}), done: make(chan struct{})}
	interval := 10 * time.Second
	if tty {
		interval = time.Second
	}
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-ticker.C:
				p.mu.Lock()
				if p.phase != "" {
					p.render()
				}
				p.mu.Unlock()
			}
		}
	}()
	return p
}

func (p *operationProgress) render() {
	if p.tty {
		fmt.Fprintf(p.out, "\r\x1b[2K%s… %s", p.phase, time.Since(p.changed).Round(time.Second))
	} else {
		fmt.Fprintf(p.out, "%s… %s\n", p.phase, time.Since(p.changed).Round(time.Second))
	}
}

func (p *operationProgress) phaseChanged(phase string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tty && p.phase != "" {
		p.render()
		fmt.Fprintln(p.out)
	}
	p.phase, p.changed = phase, time.Now()
	p.render()
}

func (p *operationProgress) finish(err error, successMessage string) {
	close(p.stop)
	<-p.done
	if p.tty && p.phase != "" {
		p.render()
		fmt.Fprintln(p.out)
	}
	message := p.label + " completed"
	if err != nil {
		message = p.label + " failed"
	} else if successMessage != "" {
		message = successMessage
	}
	fmt.Fprintf(p.out, "%s. Total: %s\n", message, time.Since(p.started).Round(time.Second))
}
