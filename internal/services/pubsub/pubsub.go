// Package pubsub provides a simple publish-subscribe mechanism for GraphQL subscriptions.
package pubsub

import (
	"slices"
	"strconv"
	"sync"
)

// Topic represents a subscription topic.
type Topic string

const (
	TopicDMXOutput               Topic = "DMX_OUTPUT_CHANGED"
	TopicProjectUpdated          Topic = "PROJECT_UPDATED"
	TopicPreviewSession          Topic = "PREVIEW_SESSION_UPDATED"
	TopicCueListPlayback         Topic = "CUE_LIST_PLAYBACK_UPDATED"
	TopicCueListDataChanged      Topic = "CUE_LIST_DATA_CHANGED"
	TopicGlobalPlaybackStatus    Topic = "GLOBAL_PLAYBACK_STATUS_UPDATED"
	TopicSystemInfo              Topic = "SYSTEM_INFO_UPDATED"
	TopicWiFiStatus              Topic = "WIFI_STATUS_UPDATED"
	TopicWiFiModeChanged         Topic = "WIFI_MODE_CHANGED"
	TopicOFLImportProgress       Topic = "OFL_IMPORT_PROGRESS"
	TopicOperationHistoryChanged Topic = "OPERATION_HISTORY_CHANGED"
	TopicLookDataChanged         Topic = "LOOK_DATA_CHANGED"
	TopicLookBoardDataChanged    Topic = "LOOK_BOARD_DATA_CHANGED"
	TopicFixtureDataChanged      Topic = "FIXTURE_DATA_CHANGED"
)

// Subscriber represents a subscription channel.
type Subscriber struct {
	// ID is a label that is unique within one PubSub. Nothing matches on it:
	// Unsubscribe matches the exact *Subscriber pointer, so two subscribers
	// with the same ID can never remove each other.
	ID      string
	Topic   Topic
	Filter  string // Optional filter value (e.g., projectId, universe)
	Channel chan interface{}
}

// PubSub manages subscriptions and message distribution.
type PubSub struct {
	mu          sync.RWMutex
	subscribers map[Topic][]*Subscriber
	nextID      int
}

// New creates a new PubSub instance.
func New() *PubSub {
	return &PubSub{
		subscribers: make(map[Topic][]*Subscriber),
	}
}

// Subscribe creates a new subscription for a topic.
func (ps *PubSub) Subscribe(topic Topic, filter string, bufferSize int) *Subscriber {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	ps.nextID++
	sub := &Subscriber{
		ID:      strconv.Itoa(ps.nextID),
		Topic:   topic,
		Filter:  filter,
		Channel: make(chan interface{}, bufferSize),
	}

	ps.subscribers[topic] = append(ps.subscribers[topic], sub)
	return sub
}

// Unsubscribe removes a subscription and closes its channel. It matches the
// exact *Subscriber returned by Subscribe; calling it again, with nil, or with
// a subscriber this PubSub does not hold, does nothing.
func (ps *PubSub) Unsubscribe(sub *Subscriber) {
	if sub == nil {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()

	subs := ps.subscribers[sub.Topic]
	for i, s := range subs {
		if s == sub {
			// Close the channel
			close(s.Channel)
			// Remove from slice. slices.Delete also clears the freed slot at
			// the end, so the removed subscriber can be garbage-collected.
			ps.subscribers[sub.Topic] = slices.Delete(subs, i, i+1)
			return
		}
	}
}

// Publish sends a message to all subscribers of a topic.
// If filter is non-empty, only sends to subscribers with matching filter or empty filter.
// The read lock is held during the sends, so Unsubscribe cannot close a channel
// in the middle of a publish. The sends never wait, so the lock is held briefly.
func (ps *PubSub) Publish(topic Topic, filter string, message interface{}) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	for _, sub := range ps.subscribers[topic] {
		// Send if no filter or filters match
		if sub.Filter == "" || filter == "" || sub.Filter == filter {
			select {
			case sub.Channel <- message:
				// Message sent
			default:
				// Channel full, skip (non-blocking)
			}
		}
	}
}

// PublishAll sends a message to all subscribers of a topic regardless of filter.
// Like Publish, it holds the read lock during the sends.
func (ps *PubSub) PublishAll(topic Topic, message interface{}) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	for _, sub := range ps.subscribers[topic] {
		select {
		case sub.Channel <- message:
			// Message sent
		default:
			// Channel full, skip (non-blocking)
		}
	}
}

// SubscriberCount returns the number of subscribers for a topic.
func (ps *PubSub) SubscriberCount(topic Topic) int {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return len(ps.subscribers[topic])
}
