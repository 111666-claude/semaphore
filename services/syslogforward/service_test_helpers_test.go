package syslogforward

import (
	"bufio"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/require"
)

// fakeStore returns a fixed set of targets for the refresh loop.
type fakeStore struct {
	mu      sync.Mutex
	targets []db.ProjectSyslogTarget
}

func (s *fakeStore) GetEnabledSyslogTargets(projectID int) ([]db.ProjectSyslogTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.ProjectSyslogTarget
	for _, t := range s.targets {
		if t.ProjectID == projectID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *fakeStore) GetAllEnabledSyslogTargets() ([]db.ProjectSyslogTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.ProjectSyslogTarget, len(s.targets))
	copy(out, s.targets)
	return out, nil
}

type fakeSecretProvider struct {
	values map[int][]string
}

func (p *fakeSecretProvider) TaskSecretValues(projectID int, taskID int) ([]string, error) {
	return p.values[taskID], nil
}

type fakeMetrics struct {
	mu          sync.Mutex
	sent        int
	dropped     int
	failures    int
	connectOK   int
	connectFail int
}

func (m *fakeMetrics) IncEventsSent(int, string)            { m.mu.Lock(); m.sent++; m.mu.Unlock() }
func (m *fakeMetrics) IncEventsDropped(int, string, string) { m.mu.Lock(); m.dropped++; m.mu.Unlock() }
func (m *fakeMetrics) IncSendFailures(int, string)          { m.mu.Lock(); m.failures++; m.mu.Unlock() }
func (m *fakeMetrics) IncConnections(_ int, _ string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ok {
		m.connectOK++
	} else {
		m.connectFail++
	}
}

// startTCPReceiver accepts connections and collects every newline-terminated
// frame, returning the address and a guarded snapshot accessor.
func startTCPReceiver(t *testing.T) (string, *receivedFrames) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	frames := &receivedFrames{cond: sync.NewCond(&sync.Mutex{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				scanner := bufio.NewScanner(c)
				scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
				for scanner.Scan() {
					frames.add(scanner.Text())
				}
			}(conn)
		}
	}()

	return ln.Addr().String(), frames
}

type receivedFrames struct {
	mu    sync.Mutex
	cond  *sync.Cond
	lines []string
}

func (r *receivedFrames) add(line string) {
	r.cond.L.Lock()
	r.lines = append(r.lines, line)
	r.cond.Broadcast()
	r.cond.L.Unlock()
}

func (r *receivedFrames) waitForCount(want int, timeout time.Duration) []string {
	deadline := time.Now().Add(timeout)
	r.cond.L.Lock()
	defer r.cond.L.Unlock()
	for len(r.lines) < want {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return append([]string(nil), r.lines...)
		}
		done := make(chan struct{})
		go func() {
			time.Sleep(remaining)
			r.cond.Broadcast()
			close(done)
		}()
		r.cond.Wait()
	}
	return append([]string(nil), r.lines...)
}

func (r *receivedFrames) snapshot() []string {
	r.cond.L.Lock()
	defer r.cond.L.Unlock()
	return append([]string(nil), r.lines...)
}

func testTarget(id, projectID int, address string) db.ProjectSyslogTarget {
	t := db.ProjectSyslogTarget{
		ID:        id,
		ProjectID: projectID,
		Name:      "target",
		Enabled:   true,
		Network:   db.SyslogTargetNetworkTCP,
		Address:   address,
	}
	t.Normalize()
	t.RetryAttempts = 2
	return t
}

func identity(projectID, taskID int) TaskIdentity {
	return TaskIdentity{ID: taskID, ProjectID: projectID, TemplateID: 1, TemplateName: "tpl", Username: "bob"}
}

// stoppedListener is a TCP listener whose address is valid but which is
// closed, so every dial against it fails immediately.
type stoppedListener struct {
	addr  string
	inner net.Listener
}

func newStoppedListener() (*stoppedListener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &stoppedListener{addr: ln.Addr().String(), inner: ln}, nil
}

func (l *stoppedListener) close() error {
	return l.inner.Close()
}
