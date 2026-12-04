package syslogforward

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/semaphoreui/semaphore/db"
)

// dialer opens the transport of one target with the configured timeout. It
// never sends a credential: receiver authentication is TLS-only.
type dialer struct{}

func newDialer() *dialer {
	return &dialer{}
}

// dial opens a fresh connection to the receiver. A fresh dial on every send
// batch keeps a receiver restart transparent: a half-open TCP connection can
// not make events look delivered.
func (d *dialer) dial(target db.ProjectSyslogTarget) (net.Conn, error) {
	timeout := target.DialTimeout()
	netDialer := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}

	switch target.Network {
	case db.SyslogTargetNetworkTLS:
		tlsConf, err := d.tlsConfig(target)
		if err != nil {
			return nil, err
		}
		return tls.DialWithDialer(&netDialer, "tcp", target.Address, tlsConf)
	case db.SyslogTargetNetworkUDP:
		return netDialer.Dial("udp", target.Address)
	default:
		return netDialer.Dial("tcp", target.Address)
	}
}

func (d *dialer) tlsConfig(target db.ProjectSyslogTarget) (*tls.Config, error) {
	conf := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The receiver is always authenticated: an empty trust decision that
		// falls back to "accept anything" would leak task output to a MITM.
		InsecureSkipVerify: false, //nolint:gosec
	}

	if host, _, err := net.SplitHostPort(target.Address); err == nil {
		conf.ServerName = host
	}
	if target.ServerName != nil {
		conf.ServerName = *target.ServerName
	}

	if target.CAFile != nil && *target.CAFile != "" {
		pem, err := os.ReadFile(*target.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read syslog CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("syslog CA file %s contains no PEM certificates", *target.CAFile)
		}
		conf.RootCAs = pool
	}

	return conf, nil
}
