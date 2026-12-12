package diagnostics

import (
	"io"
	"net/http"
	"sync"
	"time"
)

type logTopic struct {
	kind string
	id   string
}

func trackingListTopic(project string) logTopic { return logTopic{"tracking-list", project} }
func scopedUser(project, user string) string    { return project + "/" + user }

type logEvents struct {
	mu          sync.Mutex
	subscribers map[logTopic]map[chan struct{}]struct{}
	done        chan struct{}
	closeOnce   sync.Once
}

func (e *logEvents) subscribe(topic logTopic) (chan struct{}, func()) {
	subscriber := make(chan struct{}, 1)
	e.mu.Lock()
	if e.subscribers == nil {
		e.subscribers = make(map[logTopic]map[chan struct{}]struct{})
	}
	if e.subscribers[topic] == nil {
		e.subscribers[topic] = make(map[chan struct{}]struct{})
	}
	e.subscribers[topic][subscriber] = struct{}{}
	e.mu.Unlock()
	return subscriber, func() {
		e.mu.Lock()
		delete(e.subscribers[topic], subscriber)
		if len(e.subscribers[topic]) == 0 {
			delete(e.subscribers, topic)
		}
		e.mu.Unlock()
	}
}

func (e *logEvents) publish(topics ...logTopic) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, topic := range topics {
		for subscriber := range e.subscribers[topic] {
			select {
			case subscriber <- struct{}{}:
			default:
			}
		}
	}
}

func (e *logEvents) hasSubscribers(topic logTopic) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.subscribers[topic]) != 0
}

func (e *logEvents) publishDevice(userID string, installations ...string) {
	topics := []logTopic{{"user-device", userID}}
	for _, id := range installations {
		topics = append(topics, logTopic{"installation-device", id})
	}
	e.publish(topics...)
}

// CloseStreams lets active event streams exit during HTTP shutdown.
func (s *Server) CloseStreams() {
	s.events.closeOnce.Do(func() { close(s.events.done) })
}

func (s *Server) streamLogs(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	query := r.URL.Query()
	var topic logTopic
	for _, kind := range []string{"installation", "tracking", "project"} {
		if id := query.Get(kind + "Id"); id != "" {
			if topic.id != "" {
				return fail(400, "invalid_stream", "select exactly one log stream")
			}
			topic = logTopic{kind, id}
		}
	}
	if query.Has("tracking") {
		if query.Get("tracking") != "all" || topic.kind != "" {
			return fail(400, "invalid_stream", "select exactly one log or tracking stream")
		}
		topic = trackingListTopic(r.PathValue("projectId"))
	}
	update := "event: logs\ndata: changed\n\n"
	switch topic.kind {
	case "tracking-list":
		update = "event: tracking\ndata: changed\n\n"
	case "installation":
		if err := ensureDeviceScope(ctx, q, r.PathValue("projectId"), topic.id); err != nil {
			return err
		}
	case "tracking":
		user, err := trackingUser(ctx, q, r.PathValue("projectId"), topic.id)
		if err != nil {
			return err
		}
		topic = logTopic{"user", scopedUser(r.PathValue("projectId"), user)}
	case "project":
		if project := r.PathValue("projectId"); project != "" && project != topic.id {
			return fail(404, "not_found", "project was not found")
		}
		var found string
		if err := q.row(ctx, "SELECT id FROM projects WHERE id = ?", topic.id).Scan(&found); err != nil {
			return notFound(err, "project")
		}
	default:
		return fail(400, "invalid_stream", "select exactly one log stream")
	}

	changes, unsubscribe := s.events.subscribe(topic)
	defer unsubscribe()
	var deviceChanges <-chan struct{}
	if query.Get("include") == "device" && (topic.kind == "installation" || topic.kind == "user") {
		subscription, unsubscribeDevice := s.events.subscribe(logTopic{topic.kind + "-device", topic.id})
		deviceChanges = subscription
		defer unsubscribeDevice()
	}
	client := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	send := func(message string) bool {
		_ = client.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := io.WriteString(w, message)
		if err != nil || client.Flush() != nil {
			return false
		}
		// The idle interval is longer than the per-write timeout.
		_ = client.SetWriteDeadline(time.Time{})
		return true
	}
	const deviceUpdate = "event: device\ndata: changed\n\n"
	if !send(update) || (deviceChanges != nil && !send(deviceUpdate)) {
		return nil
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.events.done:
			return nil
		case <-changes:
			if !send(update) {
				return nil
			}
		case <-deviceChanges:
			if !send(deviceUpdate) {
				return nil
			}
		case <-heartbeat.C:
			if !send("event: heartbeat\ndata: alive\n\n") {
				return nil
			}
		}
	}
}
