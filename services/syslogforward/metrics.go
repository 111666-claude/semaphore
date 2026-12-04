package syslogforward

// Metrics receives the failure counters that make a receiver outage
// traceable without reading the server log. The concrete type is a thin
// adapter over the Prometheus registry; tests use a fake.
type Metrics interface {
	// IncEventsSent counts one successfully written event.
	IncEventsSent(targetID int, network string)
	// IncEventsDropped counts one event removed from a full or exhausted queue.
	IncEventsDropped(targetID int, network string, reason string)
	// IncSendFailures counts one failed send attempt.
	IncSendFailures(targetID int, network string)
	// IncConnections counts one opened connection (success or failure).
	IncConnections(targetID int, network string, success bool)
}
