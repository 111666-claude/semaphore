package db

import (
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

// Syslog transport networks. TCP and TLS keep the ordered stream the
// receiver relies on; UDP is offered for receivers that only accept it, with
// the caveat that long messages may be truncated by datagram limits.
const (
	SyslogTargetNetworkTCP = "tcp"
	SyslogTargetNetworkTLS = "tls"
	SyslogTargetNetworkUDP = "udp"
)

// DefaultSyslogTarget limits. They bound the memory a single task and a
// single receiver outage may consume; they are not a guarantee of delivery.
const (
	DefaultSyslogTargetMaxLineBytes   = 4096
	DefaultSyslogTargetMaxQueueEvents = 10000
	DefaultSyslogTargetTimeout        = 10 * time.Second
	DefaultSyslogTargetRetryAttempts  = 3
)

var syslogTargetNameRE = regexp.MustCompile(`^[!-~]{1,128}$`)

// ProjectSyslogTarget is an optional, per-project syslog destination that
// receives the ordered output lines of the project's tasks and one terminal
// event per task. It is deliberately separate from the global audit syslog
// configuration: changing a project target never touches the audit stream,
// and the table never stores a credential.
type ProjectSyslogTarget struct {
	ID        int    `db:"id" json:"id" backup:"-"`
	ProjectID int    `db:"project_id" json:"project_id" backup:"-"`
	Name      string `db:"name" json:"name" binding:"required"`

	// Enabled lets a project pause forwarding without deleting the target.
	Enabled bool `db:"enabled" json:"enabled"`

	// Network is tcp (default), tls or udp.
	Network string `db:"network" json:"network"`
	// Address is host:port of the receiver.
	Address string `db:"address" json:"address" binding:"required"`
	// Tag is the RFC 5424 APP-NAME of every sent message.
	Tag *string `db:"tag" json:"tag,omitempty"`

	// CAFile is a PEM bundle added to the system roots, used only with TLS.
	CAFile *string `db:"ca_file" json:"ca_file,omitempty"`
	// ServerName overrides the name checked in the receiver certificate (TLS).
	ServerName *string `db:"server_name" json:"server_name,omitempty"`

	// MaxLineBytes truncates one output line to this many bytes.
	MaxLineBytes int `db:"max_line_bytes" json:"max_line_bytes,omitempty"`
	// MaxQueueEvents bounds the in-memory FIFO of events waiting to be sent.
	MaxQueueEvents int `db:"max_queue_events" json:"max_queue_events,omitempty"`
	// Timeout limits one connect and one write. Stored as a string so the
	// configuration reads the same way as the audit syslog settings.
	Timeout string `db:"timeout" json:"timeout,omitempty"`
	// RetryAttempts bounds the retries of one failed send (1 means no retry).
	RetryAttempts int `db:"retry_attempts" json:"retry_attempts,omitempty"`
}

// Normalize fills the defaults and trims the human-entered fields. It runs
// before validation on create and update.
func (t *ProjectSyslogTarget) Normalize() {
	t.Name = strings.TrimSpace(t.Name)
	t.Network = strings.TrimSpace(strings.ToLower(t.Network))
	if t.Network == "" {
		t.Network = SyslogTargetNetworkTCP
	}
	t.Address = strings.TrimSpace(t.Address)
	trimOptional(&t.Tag)
	trimOptional(&t.CAFile)
	trimOptional(&t.ServerName)
	t.Timeout = strings.TrimSpace(t.Timeout)

	if t.MaxLineBytes <= 0 {
		t.MaxLineBytes = DefaultSyslogTargetMaxLineBytes
	}
	if t.MaxQueueEvents <= 0 {
		t.MaxQueueEvents = DefaultSyslogTargetMaxQueueEvents
	}
	if t.Timeout == "" {
		t.Timeout = DefaultSyslogTargetTimeout.String()
	}
	if t.RetryAttempts <= 0 {
		t.RetryAttempts = DefaultSyslogTargetRetryAttempts
	}
}

// Validate checks the fields a send depends on. It never accepts a network
// credential embedded in the address: the destination is network-only.
func (t *ProjectSyslogTarget) Validate() error {
	t.Normalize()

	if !syslogTargetNameRE.MatchString(t.Name) {
		return common_errors.NewValidationError("name must be 1-128 printable ASCII characters without spaces")
	}

	switch t.Network {
	case SyslogTargetNetworkTCP, SyslogTargetNetworkTLS, SyslogTargetNetworkUDP:
	default:
		return common_errors.NewValidationError("network must be tcp, tls or udp")
	}

	if strings.Contains(t.Address, "@") {
		return common_errors.NewValidationError("address must not contain credentials")
	}

	host, port, err := net.SplitHostPort(t.Address)
	if err != nil || host == "" || port == "" {
		return common_errors.NewValidationError("address must be host:port, for example siem.example:6514")
	}

	if t.Tag != nil && !syslogTargetNameRE.MatchString(*t.Tag) {
		return common_errors.NewValidationError("tag must be 1-128 printable ASCII characters without spaces")
	}

	if t.MaxLineBytes < 128 || t.MaxLineBytes > 65535 {
		return common_errors.NewValidationError("max_line_bytes must be between 128 and 65535")
	}
	if t.MaxQueueEvents < 100 || t.MaxQueueEvents > 100000 {
		return common_errors.NewValidationError("max_queue_events must be between 100 and 100000")
	}
	if t.RetryAttempts < 1 || t.RetryAttempts > 10 {
		return common_errors.NewValidationError("retry_attempts must be between 1 and 10")
	}

	if _, err := time.ParseDuration(t.Timeout); err != nil {
		return common_errors.NewValidationError(fmt.Sprintf("timeout must be a duration such as %s", DefaultSyslogTargetTimeout))
	}

	return nil
}

// EffectiveTag returns the APP-NAME to stamp on every message.
func (t *ProjectSyslogTarget) EffectiveTag() string {
	if t.Tag != nil && *t.Tag != "" {
		return *t.Tag
	}
	return "semaphore"
}

// trimOptional trims an optional string pointer and drops an empty value to
// nil so it is stored as NULL.
func trimOptional(p **string) {
	if *p == nil {
		return
	}
	trimmed := strings.TrimSpace(**p)
	if trimmed == "" {
		*p = nil
		return
	}
	*p = &trimmed
}

// stringValue dereferences an optional string, returning "" when unset.
func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// DialTimeout parses the configured timeout, falling back to the default.
func (t *ProjectSyslogTarget) DialTimeout() time.Duration {
	if d, err := time.ParseDuration(t.Timeout); err == nil && d > 0 {
		return d
	}
	return DefaultSyslogTargetTimeout
}
