package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProjectSyslogTarget_Validate_TableDriven(t *testing.T) {
	valid := func() ProjectSyslogTarget {
		return ProjectSyslogTarget{
			ProjectID: 1,
			Name:      "siem-primary",
			Enabled:   true,
			Network:   "tcp",
			Address:   "siem.example:6514",
		}
	}

	tests := []struct {
		name      string
		mutate    func(*ProjectSyslogTarget)
		wantErr   bool
		errSubstr string
	}{
		{"valid minimal", func(t *ProjectSyslogTarget) {}, false, ""},
		{"valid tls with ca", func(t *ProjectSyslogTarget) {
			t.Network = "tls"
			t.CAFile = strPtrLocal("/etc/ssl/cert.pem")
			t.ServerName = strPtrLocal("siem.example")
		}, false, ""},
		{"valid udp", func(t *ProjectSyslogTarget) { t.Network = "udp" }, false, ""},
		{"empty network defaults to tcp", func(t *ProjectSyslogTarget) { t.Network = "" }, false, ""},
		{"empty name", func(t *ProjectSyslogTarget) { t.Name = " " }, true, "name"},
		{"name with space", func(t *ProjectSyslogTarget) { t.Name = "a b" }, true, "name"},
		{"unsupported network", func(t *ProjectSyslogTarget) { t.Network = "sctp" }, true, "network"},
		{"address without port", func(t *ProjectSyslogTarget) { t.Address = "siem.example" }, true, "host:port"},
		{"address with credentials", func(t *ProjectSyslogTarget) { t.Address = "user:pass@siem.example:6514" }, true, "credentials"},
		{"line limit too low", func(t *ProjectSyslogTarget) { t.MaxLineBytes = 10 }, true, "max_line_bytes"},
		{"line limit too high", func(t *ProjectSyslogTarget) { t.MaxLineBytes = 100000 }, true, "max_line_bytes"},
		{"queue too small", func(t *ProjectSyslogTarget) { t.MaxQueueEvents = 10 }, true, "max_queue_events"},
		{"retry out of range", func(t *ProjectSyslogTarget) { t.RetryAttempts = 50 }, true, "retry_attempts"},
		{"bad timeout", func(t *ProjectSyslogTarget) { t.Timeout = "soon" }, true, "timeout"},
		{"bad tag", func(t *ProjectSyslogTarget) { t.Tag = strPtrLocal("a b") }, true, "tag"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := valid()
			tt.mutate(&target)
			err := target.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errSubstr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestProjectSyslogTarget_Normalize_Defaults(t *testing.T) {
	target := ProjectSyslogTarget{Name: "x", Address: "h:1"}
	target.Normalize()

	assert.Equal(t, SyslogTargetNetworkTCP, target.Network)
	assert.Equal(t, DefaultSyslogTargetMaxLineBytes, target.MaxLineBytes)
	assert.Equal(t, DefaultSyslogTargetMaxQueueEvents, target.MaxQueueEvents)
	assert.Equal(t, DefaultSyslogTargetRetryAttempts, target.RetryAttempts)
	assert.Equal(t, "10s", target.Timeout)
	assert.Equal(t, "semaphore", target.EffectiveTag())

	target.Tag = strPtrLocal("custom")
	assert.Equal(t, "custom", target.EffectiveTag())
}

func strPtrLocal(s string) *string {
	return &s
}
