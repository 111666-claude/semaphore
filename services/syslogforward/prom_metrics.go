package syslogforward

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
)

// PromMetrics adapts the forwarding counters to the shared Prometheus
// registry. Labels keep a target identifiable after it is deleted without
// unbounded cardinality: target_id is bounded by configuration and network
// has three values.
type PromMetrics struct {
	eventsSent    *prometheus.CounterVec
	eventsDropped *prometheus.CounterVec
	sendFailures  *prometheus.CounterVec
	connections   *prometheus.CounterVec
}

// NewPromMetrics builds the collectors. Register the returned slice through
// Metrics.Register once.
func NewPromMetrics() (*PromMetrics, []prometheus.Collector) {
	labels := []string{"syslog_target_id", "network"}

	eventsSent := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "semaphore_syslog_forward_events_sent_total",
		Help: "Task output and terminal events written to a project syslog target.",
	}, labels)

	eventsDropped := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "semaphore_syslog_forward_events_dropped_total",
		Help: "Events a project syslog target could not accept, by drop reason.",
	}, []string{"syslog_target_id", "network", "reason"})

	sendFailures := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "semaphore_syslog_forward_send_failures_total",
		Help: "Failed send attempts against a project syslog target, including retries.",
	}, labels)

	connections := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "semaphore_syslog_forward_connections_total",
		Help: "Connection attempts to a project syslog target, by outcome.",
	}, []string{"syslog_target_id", "network", "success"})

	return &PromMetrics{
		eventsSent:    eventsSent,
		eventsDropped: eventsDropped,
		sendFailures:  sendFailures,
		connections:   connections,
	}, []prometheus.Collector{eventsSent, eventsDropped, sendFailures, connections}
}

func (m *PromMetrics) IncEventsSent(targetID int, network string) {
	m.eventsSent.WithLabelValues(idLabel(targetID), network).Inc()
}

func (m *PromMetrics) IncEventsDropped(targetID int, network string, reason string) {
	m.eventsDropped.WithLabelValues(idLabel(targetID), network, reason).Inc()
}

func (m *PromMetrics) IncSendFailures(targetID int, network string) {
	m.sendFailures.WithLabelValues(idLabel(targetID), network).Inc()
}

func (m *PromMetrics) IncConnections(targetID int, network string, success bool) {
	m.connections.WithLabelValues(idLabel(targetID), network, boolLabel(success)).Inc()
}

func idLabel(id int) string {
	return strconv.Itoa(id)
}

func boolLabel(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
