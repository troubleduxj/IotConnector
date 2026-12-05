package api

import (
	"sync"
	"testing"
)

// TestWSHubConcurrentBroadcastAndRemove verifies that removing a client while
// other goroutines concurrently broadcast never panics with "send on closed channel".
func TestWSHubConcurrentBroadcastAndRemove(t *testing.T) {
	hub := newWSHub()
	const workers = 16
	const iterations = 200

	var wg sync.WaitGroup
	// Broadcasters
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				hub.broadcast(map[string]any{"type": "tags-batch", "seq": j}, true)
				hub.broadcast(map[string]any{"type": "channel-status", "seq": j}, false)
			}
		}()
	}

	// Add/remove churn
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations/4; j++ {
				client := &wsClient{
					send:       make(chan []byte, 4),
					done:       make(chan struct{}),
					subscribed: true,
				}
				hub.add(client)
				// Drain a message if present, then remove while broadcasts continue.
				select {
				case <-client.send:
				default:
				}
				hub.remove(client)
				// Removing twice must also be safe.
				hub.remove(client)
			}
		}()
	}
	wg.Wait()
}
