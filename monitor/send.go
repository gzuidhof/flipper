package monitor

import "context"

// send sends v on ch, unless ctx is done first. It returns false if ctx is done.
//
// Channels between the goroutines are never closed: a closed channel panics on send, and a goroutine that stops
// can't know whether another one is about to send. Senders give up once the context is done instead.
func send[T any](ctx context.Context, ch chan<- T, v T) bool {
	select {
	case ch <- v:
		return true
	case <-ctx.Done():
		return false
	}
}
