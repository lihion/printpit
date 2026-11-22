package events

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recv lit un événement avec un délai maximal, ou fait échouer le test.
func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("aucun événement reçu")
		return Event{}
	}
}

func TestPublishFanOut(t *testing.T) {
	b := NewBus()
	ch1, cancel1 := b.Subscribe(4)
	defer cancel1()
	ch2, cancel2 := b.Subscribe(4)
	defer cancel2()

	b.Publish(Event{Type: "job.created", Data: "x"})

	assert.Equal(t, Event{Type: "job.created", Data: "x"}, recv(t, ch1))
	assert.Equal(t, Event{Type: "job.created", Data: "x"}, recv(t, ch2))
}

func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	b := NewBus()
	slow, cancelSlow := b.Subscribe(1)
	defer cancelSlow()
	fast, cancelFast := b.Subscribe(200)
	defer cancelFast()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			b.Publish(Event{Type: "job.updated", Data: i})
		}
		close(done)
	}()

	// Borne large : on vérifie l'absence de blocage, pas la performance.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish bloqué par un abonné lent")
	}

	// L'abonné lent n'a conservé que le premier événement ; les autres sont abandonnés.
	assert.Len(t, slow, 1)
	assert.Equal(t, 0, recv(t, slow).Data)
	// L'abonné rapide a tout reçu.
	assert.Len(t, fast, 100)
}

func TestCancelClosesChannel(t *testing.T) {
	b := NewBus()
	ch, cancel := b.Subscribe(1)
	cancel()

	_, ok := <-ch
	require.False(t, ok, "le canal doit être fermé après cancel")

	// Annulation idempotente et Publish sans abonné : aucun panic.
	cancel()
	b.Publish(Event{Type: "jobs.cleared"})
}
