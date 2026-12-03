package pubsub

import (
	"testing"
	"time"
)

// testDeliveryWhileSubscribersLeave publishes while other subscribers leave.
// The first subscriber gets each message while the publish call is still
// sending to the thousands behind it. That is the moment two others leave.
func testDeliveryWhileSubscribersLeave(t *testing.T, publish func(ps *PubSub, message int)) {
	t.Helper()
	const (
		messages = 500
		leavers  = 4000
	)

	ps := New()
	subscribe := func(buffer int) *Subscriber {
		return ps.Subscribe(TopicDMXOutput, "1", buffer)
	}
	signal := subscribe(messages)
	var early, late []*Subscriber
	for i := 0; i < leavers/2; i++ {
		early = append(early, subscribe(1))
	}
	stayer := subscribe(messages)
	for i := 0; i < leavers/2; i++ {
		late = append(late, subscribe(1))
	}

	left := make(chan struct{})
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for i := 0; ; i++ {
			select {
			case <-signal.Channel:
			case <-stop:
				return
			}
			ps.Unsubscribe(late[len(late)-1-i])
			ps.Unsubscribe(early[i])
			select {
			case left <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()

	panicked := func() (p any) {
		defer func() { p = recover() }()
		for message := 0; message < messages; message++ {
			publish(ps, message)
			select {
			case <-left:
			case <-time.After(10 * time.Second):
				t.Fatalf("no subscriber left after message %d", message)
			}
		}
		return nil
	}()
	close(stop)
	<-finished

	if panicked != nil {
		t.Fatalf("publishing panicked while a subscriber left: %v", panicked)
	}
	if got, want := ps.SubscriberCount(TopicDMXOutput), leavers+2-2*messages; got != want {
		t.Errorf("SubscriberCount = %d, want %d", got, want)
	}

	// The subscriber that stayed gets every message once, in order.
	for want := 0; want < messages; want++ {
		select {
		case got := <-stayer.Channel:
			if got != want {
				t.Fatalf("remaining subscriber got message %v, want %d", got, want)
			}
		default:
			t.Fatalf("remaining subscriber is missing message %d", want)
		}
	}
	if n := len(stayer.Channel); n != 0 {
		t.Errorf("remaining subscriber got %d extra messages", n)
	}

	// Every subscriber that left has a closed channel, so its loop can end.
	for i := 0; i < messages; i++ {
		for _, sub := range []*Subscriber{early[i], late[len(late)-1-i]} {
			if !closedAfterDrain(sub.Channel) {
				t.Fatalf("channel of a subscriber that left after message %d is still open", i)
			}
		}
	}
}

// closedAfterDrain reads the buffered messages and reports whether ch is closed.
func closedAfterDrain(ch <-chan interface{}) bool {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return true
			}
		default:
			return false
		}
	}
}

func TestPublish_WhileSubscribersLeave(t *testing.T) {
	testDeliveryWhileSubscribersLeave(t, func(ps *PubSub, message int) {
		ps.Publish(TopicDMXOutput, "1", message)
	})
}

func TestPublishAll_WhileSubscribersLeave(t *testing.T) {
	testDeliveryWhileSubscribersLeave(t, func(ps *PubSub, message int) {
		ps.PublishAll(TopicDMXOutput, message)
	})
}
