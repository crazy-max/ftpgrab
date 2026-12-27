package ftp

import (
	stderrors "errors"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/crazy-max/ftpgrab/v7/internal/config"
	"github.com/rs/zerolog/log"
)

// recoveryPauses precede the attempts to replace the last session. They come 0,
// 1, 4 and 14 seconds after it failed, as a server can count dropped sessions for
// a while. There are no more in a run, so a server that keeps dropping sessions
// cannot hold it up for long.
var recoveryPauses = []time.Duration{0, time.Second, 3 * time.Second, 10 * time.Second}

// limitRetry is the time after losing a session when a limit reached since then is
// tested again, as the lost sessions may have caused it.
const limitRetry = 15 * time.Second

// pool lends an exclusive FTP session to each operation. The grabber bounds the
// number of concurrent operations, so connections are created only as needed.
type pool struct {
	common      config.ServerCommon
	connectFunc func() (*Client, error)
	mu          sync.Mutex
	available   *sync.Cond
	sessions    []*Client
	idle        []*Client
	connecting  bool
	limited     bool
	retryAt     time.Time // When to test the limit again, zero for never.
	timedOut    bool      // The next connection attempt is a retry after a timeout.
	expanded    bool      // A second session was opened or attempted.
	recoveries  int       // Attempts to replace the last session in this run.
	closed      bool
}

func newPool(client *Client) *pool {
	p := &pool{
		common:      client.Common(),
		connectFunc: client.newSession,
		sessions:    []*Client{client},
		idle:        []*Client{client},
	}
	p.available = sync.NewCond(&p.mu)
	return p
}

func (p *pool) Common() config.ServerCommon {
	return p.common
}

func (p *pool) acquire() (*Client, error) {
	p.mu.Lock()
	for {
		if p.closed {
			p.mu.Unlock()
			return nil, net.ErrClosed
		}
		// A limit reached after losing a session may be over by now.
		if p.limited && !p.retryAt.IsZero() && !time.Now().Before(p.retryAt) {
			p.limited = false
			p.retryAt = time.Time{}
		}
		// The last session is kept after a failed reconnect. In a run that never
		// tried a second session, that failure is final. Otherwise the server may
		// only be counting others that dropped too, so try to replace it first.
		replace := p.expanded && len(p.idle) > 0 && p.idle[len(p.idle)-1].connectErr != nil &&
			p.recoveries < len(recoveryPauses)
		if len(p.idle) > 0 && !replace {
			session := p.idle[len(p.idle)-1]
			p.idle = p.idle[:len(p.idle)-1]
			p.mu.Unlock()
			return session, nil
		}
		if p.connecting || (p.limited && !replace) {
			p.available.Wait()
			continue
		}
		// Dial outside the lock so active sessions can finish and be reused.
		// Permit only one pending connection attempt to avoid a login burst.
		p.connecting = true
		p.expanded = true
		var pause time.Duration
		if replace {
			pause = recoveryPauses[p.recoveries]
		}
		p.mu.Unlock()
		time.Sleep(pause)
		session, err := p.connectFunc()
		p.mu.Lock()
		p.connecting = false
		if replace {
			p.recoveries++
		}
		p.available.Broadcast()
		if p.closed {
			p.mu.Unlock()
			if err == nil {
				p.release(session)
			}
			return nil, net.ErrClosed
		}
		switch {
		case err == nil:
			// A failed session is of no use next to a working one.
			if i := slices.IndexFunc(p.idle, func(c *Client) bool { return c.connectErr != nil }); i >= 0 {
				failed := p.idle[i]
				p.idle = slices.Delete(p.idle, i, i+1)
				p.sessions = slices.DeleteFunc(p.sessions, func(c *Client) bool { return c == failed })
				// The limit may have been hit because of the dropped sessions.
				p.limited = false
			}
			p.timedOut = false
			p.sessions = append(p.sessions, session)
			p.idle = append(p.idle, session)
		case replace:
			log.Warn().Err(err).Int("attempt", p.recoveries).Msg("Cannot replace the last FTP session")
			if isTimeoutError(err) {
				// The server is silent rather than full, so do not wait for it again.
				p.recoveries = len(recoveryPauses)
			}
			if p.recoveries == len(recoveryPauses) {
				p.limited = true
			}
		case isTimeoutError(err) && !p.timedOut:
			// One slow login does not mean that the server refuses more
			// sessions. Try once more before settling for fewer.
			p.timedOut = true
			log.Warn().Err(err).Int("sessions", len(p.sessions)).Msg("Timed out opening additional FTP session, trying once more")
		default:
			p.timedOut = false
			p.limited = true
			log.Warn().Err(err).Int("sessions", len(p.sessions)).Msg("Cannot open additional FTP session, continuing with fewer connections")
		}
	}
}

func (p *pool) release(session *Client) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		if err := session.Close(); err != nil {
			log.Warn().Err(err).Msg("Cannot close returned FTP session")
		}
		return
	}
	if session.connectErr != nil && len(p.sessions) > 1 {
		// A failed reconnect is cached by Client. Retire that session rather
		// than repeatedly lending it while healthy sessions remain. Keep the
		// last session's cached error to fail fast once it cannot be replaced.
		p.sessions = slices.DeleteFunc(p.sessions, func(c *Client) bool {
			return c == session
		})
		p.limited = false
		p.retryAt = time.Now().Add(limitRetry)
		// Workers may be waiting while long downloads use the other sessions.
		time.AfterFunc(limitRetry, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.available.Broadcast()
		})
	} else {
		p.idle = append(p.idle, session)
	}
	p.available.Broadcast()
	p.mu.Unlock()
}

func (p *pool) ReadDir(dir string) ([]os.FileInfo, error) {
	session, err := p.acquire()
	if err != nil {
		return nil, err
	}
	defer p.release(session)
	return session.ReadDir(dir)
}

func (p *pool) Retrieve(filename string, dest io.Writer) error {
	session, err := p.acquire()
	if err != nil {
		return err
	}
	defer p.release(session)
	return session.Retrieve(filename, dest)
}

func (p *pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.available.Broadcast()
	idle := p.idle
	p.sessions = nil
	p.idle = nil
	p.mu.Unlock()
	// Active operations and pending connections close their own sessions when
	// they return. Signal handling must not wait for a long-running transfer.
	var errs []error
	for _, session := range idle {
		errs = append(errs, session.Close())
	}
	return stderrors.Join(errs...)
}
