package ftp

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crazy-max/ftpgrab/v7/internal/config"
	ftplib "github.com/jlaffaye/ftp"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPoolConcurrentTransfers(t *testing.T) {
	for _, connections := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("connections=%d", connections), func(t *testing.T) {
			gate := make(chan struct{})
			var release sync.Once
			t.Cleanup(func() { release.Do(func() { close(gate) }) })
			started := make(chan struct{}, 16)
			var conns []*stubFTPConn
			var active atomic.Int32
			newSession := func() *Client {
				var busy atomic.Bool
				conn := &stubFTPConn{
					retrFunc: func(filename string) (io.ReadCloser, error) {
						assert.False(t, busy.Swap(true), "FTP session used concurrently")
						assert.LessOrEqual(t, active.Add(1), int32(connections))
						started <- struct{}{}
						<-gate
						return &stubReadCloser{
							data: bytes.NewBufferString(filename),
							closeFunc: func() {
								busy.Store(false)
								active.Add(-1)
							},
						}, nil
					},
				}
				conns = append(conns, conn)
				return &Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: conn}
			}
			p := newPool(newSession())
			attempts := 0
			p.connectFunc = func() (*Client, error) {
				attempts++
				if len(conns) == connections {
					return nil, errors.New("connection limit reached")
				}
				return newSession(), nil
			}
			var workers sync.WaitGroup
			for i := range 3 {
				workers.Go(func() {
					for j := range 3 {
						filename := fmt.Sprintf("/file-%d-%d", i, j)
						var dest bytes.Buffer
						if err := p.Retrieve(filename, &dest); err != nil {
							t.Error(err)
							return
						}
						assert.Equal(t, filename, dest.String())
					}
				})
			}
			done := make(chan struct{})
			go func() {
				workers.Wait()
				close(done)
			}()
			t.Cleanup(func() {
				release.Do(func() { close(gate) })
				<-done
				assert.NoError(t, p.Close())
			})
			for range connections {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("FTP transfers did not overlap")
				}
			}
			if connections < 3 {
				require.Eventually(t, func() bool {
					p.mu.Lock()
					defer p.mu.Unlock()
					return p.limited
				}, 5*time.Second, time.Millisecond)
			}
			release.Do(func() { close(gate) })
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("FTP transfers did not finish")
			}
			assert.Len(t, conns, connections)
			assert.Equal(t, min(connections, 2), attempts)
			assert.NoError(t, p.Close())
			assert.NoError(t, p.Close())
			for _, conn := range conns {
				assert.Equal(t, 1, conn.quitCall)
			}
			require.ErrorIs(t, p.Retrieve("/after-close", io.Discard), net.ErrClosed)
			_, err := p.ReadDir("/")
			require.ErrorIs(t, err, net.ErrClosed)
		})
	}
}

func TestPoolRetriesTimedOutConnection(t *testing.T) {
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	refused := errors.New("530 Too many connections")
	for _, tc := range []struct {
		name     string
		dials    []error // Outcome of each connection attempt, in order.
		sessions int
	}{
		{name: "one timeout", dials: []error{timeout, nil, nil}, sessions: 3},
		{name: "two timeouts", dials: []error{timeout, timeout}, sessions: 1},
		{name: "refused", dials: []error{refused}, sessions: 1},
		{name: "refused after a timeout", dials: []error{timeout, refused}, sessions: 1},
		{name: "timeouts apart", dials: []error{timeout, nil, timeout, nil}, sessions: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPool(&Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: &stubFTPConn{}})
				attempts := 0
				p.connectFunc = func() (*Client, error) {
					attempts++
					if attempts > len(tc.dials) {
						return nil, refused
					}
					if err := tc.dials[attempts-1]; err != nil {
						return nil, err
					}
					return &Client{ftp: &stubFTPConn{}}, nil
				}
				// Three operations hold their session, so each one wants its own.
				finish := make(chan struct{})
				var active atomic.Int32
				var operations sync.WaitGroup
				for range 3 {
					operations.Go(func() {
						session, err := p.acquire()
						if err != nil {
							t.Error(err)
							return
						}
						active.Add(1)
						<-finish
						p.release(session)
					})
				}
				synctest.Wait()
				assert.Equal(t, tc.sessions, int(active.Load()))
				assert.Equal(t, len(tc.dials), attempts)
				close(finish)
				operations.Wait()
				assert.NoError(t, p.Close())
			})
		})
	}
}

func TestPoolRetiresFailedSession(t *testing.T) {
	p := newPool(&Client{cfg: (&config.ServerFTP{}).GetDefaults()})
	defer p.Close()
	failed, err := p.acquire()
	require.NoError(t, err)
	healthy := &Client{ftp: &stubFTPConn{}}
	p.connectFunc = func() (*Client, error) { return healthy, nil }
	other, err := p.acquire()
	require.NoError(t, err)
	failed.connectErr = errors.New("reconnect failed")
	p.release(failed)
	replacement := &Client{ftp: &stubFTPConn{}}
	p.connectFunc = func() (*Client, error) { return replacement, nil }
	next, err := p.acquire()
	require.NoError(t, err)
	assert.Same(t, replacement, next)
	p.release(next)
	p.release(other)
}

// limitedServer refuses logins once limit sessions are open. A dropped session
// still counts for the time it lingers.
type limitedServer struct {
	limit    int
	lingers  time.Duration
	breaks   string // Directory whose listing drops the session.
	mu       sync.Mutex
	open     int
	attempts []time.Time
	err      error // Outcome of refused logins.
	conns    []*limitedConn
}

type limitedConn struct {
	*stubFTPConn
	server  *limitedServer
	dropped bool
}

func (s *limitedServer) dial(string, netDialFunc, ...ftplib.DialOption) (ftpConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts = append(s.attempts, time.Now())
	if s.open >= s.limit {
		return nil, s.err
	}
	s.open++
	conn := &limitedConn{stubFTPConn: &stubFTPConn{}, server: s}
	s.conns = append(s.conns, conn)
	return conn, nil
}

// dropAll breaks every session at once.
func (s *limitedServer) dropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.conns {
		conn.drop()
	}
}

func (c *limitedConn) drop() {
	if c.dropped || c.quitCall > 0 {
		return
	}
	c.dropped = true
	time.AfterFunc(c.server.lingers, func() {
		c.server.mu.Lock()
		defer c.server.mu.Unlock()
		c.server.open--
	})
}

func (c *limitedConn) List(dir string) ([]*ftplib.Entry, error) {
	time.Sleep(100 * time.Millisecond)
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	if dir == c.server.breaks {
		c.drop()
	}
	if c.dropped {
		return nil, io.EOF
	}
	return []*ftplib.Entry{{Name: "file"}}, nil
}

func (c *limitedConn) Quit() error {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	c.quitCall++
	if !c.dropped {
		c.server.open--
	}
	return nil
}

func (s *limitedServer) pool(t *testing.T) *pool {
	client := &Client{cfg: (&config.ServerFTP{}).GetDefaults(), dial: s.dial}
	require.NoError(t, client.connect())
	return newPool(client)
}

// list reads directories at once, then the failed ones again one by one like the
// grabber does. It returns how many failed twice.
func list(t *testing.T, p *pool, dirs ...string) int {
	var mu sync.Mutex
	var failed []string
	var listings sync.WaitGroup
	for _, dir := range dirs {
		listings.Go(func() {
			entries, err := p.ReadDir(dir)
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed = append(failed, dir)
				return
			}
			assert.Len(t, entries, 1)
		})
	}
	listings.Wait()
	lost := 0
	for _, dir := range failed {
		if _, err := p.ReadDir(dir); err != nil {
			lost++
		}
	}
	return lost
}

func TestPoolRecoversWhenEverySessionDrops(t *testing.T) {
	refused := errors.New("421 Too many connections")
	for _, tc := range []struct {
		name    string
		limit   int
		lingers time.Duration
		err     error
		lost    bool
		last    time.Duration // Time of the last login since the sessions dropped.
	}{
		{name: "dropped sessions count briefly", limit: 2, lingers: 500 * time.Millisecond, err: refused, last: time.Second},
		{name: "for a few seconds", limit: 2, lingers: 2 * time.Second, err: refused, last: 4 * time.Second},
		{name: "for longer", limit: 2, lingers: 12 * time.Second, err: refused, last: 14 * time.Second},
		{name: "second login refused", limit: 1, lingers: 2 * time.Second, err: refused, last: 4 * time.Second},
		{name: "for too long", limit: 2, lingers: time.Hour, err: refused, lost: true, last: 14 * time.Second},
		{name: "server went silent", limit: 2, lingers: time.Hour, err: timeoutError{}, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &limitedServer{limit: tc.limit, lingers: tc.lingers, err: tc.err}
				p := server.pool(t)
				start := time.Now()
				time.AfterFunc(50*time.Millisecond, server.dropAll)
				failed := list(t, p, "/a", "/b")
				if tc.lost {
					assert.Equal(t, 2, failed)
					attempts := len(server.attempts)
					assert.Equal(t, 2, list(t, p, "/a", "/b"))
					assert.Len(t, server.attempts, attempts, "a lost server must fail fast")
				} else {
					assert.Zero(t, failed)
				}
				// Every failure shows 100ms after the start.
				last := server.attempts[len(server.attempts)-1].Sub(start)
				assert.Equal(t, tc.last, last.Truncate(time.Second))
				require.NoError(t, p.Close())
				for i, conn := range server.conns {
					assert.Equal(t, 1, conn.quitCall, "session %d", i)
				}
			})
		})
	}
}

func TestPoolGrowsAgainAfterSessionsDrop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One login is free, so one session reconnects at once while the server
		// still counts the others and refuses to replace them.
		server := &limitedServer{limit: 4, lingers: 3 * time.Second, err: errors.New("421 Too many connections")}
		p := server.pool(t)
		require.Zero(t, list(t, p, "/a", "/b", "/c"))
		require.Len(t, p.sessions, 3)
		time.AfterFunc(50*time.Millisecond, server.dropAll)
		assert.Zero(t, list(t, p, "/a", "/b", "/c"))
		assert.Zero(t, list(t, p, "/a", "/b", "/c"))
		require.True(t, p.limited)
		require.Len(t, p.sessions, 1)

		time.Sleep(limitRetry)
		assert.Zero(t, list(t, p, "/a", "/b", "/c"))
		assert.Len(t, p.sessions, 3)
		assert.Zero(t, p.retryAt, "the limit must be tested again only once")
		require.NoError(t, p.Close())
	})
}

func TestPoolGrowsAgainDuringLongDownloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := errors.New("421 Too many connections")
		connected := func() *Client { return &Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: &stubFTPConn{}} }
		p := newPool(connected())
		p.connectFunc = func() (*Client, error) { return connected(), nil }
		busy, err := p.acquire()
		require.NoError(t, err)
		lost, err := p.acquire()
		require.NoError(t, err)

		lost.connectErr = refused
		p.release(lost)
		full := time.Now().Add(time.Second)
		p.connectFunc = func() (*Client, error) {
			if time.Now().Before(full) {
				return nil, refused
			}
			return connected(), nil
		}
		waited := make(chan time.Duration)
		go func() {
			start := time.Now()
			session, err := p.acquire()
			if err != nil {
				t.Error(err)
			} else {
				p.release(session)
			}
			waited <- time.Since(start)
		}()
		// The server has room again after a second, but the other session is busy.
		assert.Equal(t, limitRetry, <-waited)
		p.release(busy)
		require.NoError(t, p.Close())
	})
}

func TestPoolBreakingDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sessions = 6
		server := &limitedServer{limit: sessions, lingers: 2 * time.Second, err: errors.New("421 Too many connections"), breaks: "/bad"}
		p := server.pool(t)
		require.Zero(t, list(t, p, "/a", "/b", "/c", "/d", "/e", "/f"))
		require.Len(t, p.sessions, sessions)

		assert.Equal(t, 1, list(t, p, "/bad"))
		assert.Len(t, p.sessions, sessions-2, "a directory must not break every session")

		// However often sessions break, a run only waits for a server once.
		start := time.Now()
		for range 100 {
			assert.Equal(t, 1, list(t, p, "/bad"))
		}
		assert.Less(t, time.Since(start), 20*time.Second)
		require.NoError(t, p.Close())
	})
}

func TestPoolRecoveryKeepsHealthySession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := func() (*Client, *stubFTPConn) {
			conn := &stubFTPConn{}
			return &Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: conn}, conn
		}
		last, _ := client()
		healthy, healthyConn := client()
		p := newPool(last)
		borrowed, err := p.acquire()
		require.NoError(t, err)
		// The last session fails while another one is still connecting.
		p.connectFunc = func() (*Client, error) {
			time.Sleep(time.Second)
			return healthy, nil
		}
		var operation sync.WaitGroup
		operation.Go(func() {
			session, err := p.acquire()
			if assert.NoError(t, err) {
				assert.Same(t, healthy, session)
				p.release(session)
			}
		})
		synctest.Wait()
		borrowed.ftp, borrowed.connectErr = nil, errors.New("reconnect refused")
		p.release(borrowed)
		operation.Wait()
		assert.Equal(t, []*Client{healthy}, p.sessions)
		session, err := p.acquire()
		require.NoError(t, err)
		assert.Same(t, healthy, session)
		p.release(session)
		require.NoError(t, p.Close())
		assert.Equal(t, 1, healthyConn.quitCall)
	})
}

func TestPoolPreservesLastSessionReconnectFailure(t *testing.T) {
	conn := &stubFTPConn{retrErr: net.ErrClosed}
	dials := 0
	p := newPool(&Client{
		cfg: (&config.ServerFTP{}).GetDefaults(),
		ftp: conn,
		dial: func(string, netDialFunc, ...ftplib.DialOption) (ftpConn, error) {
			dials++
			return nil, errors.New("server unavailable")
		},
	})
	defer p.Close()
	require.ErrorIs(t, p.Retrieve("/first", io.Discard), net.ErrClosed)
	for range 3 {
		require.ErrorContains(t, p.Retrieve("/next", io.Discard), "server unavailable")
	}
	_, err := p.ReadDir("/source")
	require.ErrorContains(t, err, "server unavailable")
	assert.Equal(t, 1, dials, "a cached reconnect failure must fail fast for subsequent files")
	assert.Equal(t, 1, conn.quitCall)
}

func TestPoolCloseDuringRetrieve(t *testing.T) {
	started := make(chan struct{})
	finish := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(finish) }) })
	conn := &stubFTPConn{
		retrFunc: func(string) (io.ReadCloser, error) {
			close(started)
			<-finish
			return io.NopCloser(bytes.NewBufferString("payload")), nil
		},
	}
	p := newPool(&Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: conn})
	retrieved := make(chan error, 1)
	go func() { retrieved <- p.Retrieve("/file", io.Discard) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not start")
	}
	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for an in-flight transfer")
	}
	assert.Zero(t, conn.quitCall, "a borrowed session must remain exclusive to its operation")
	release.Do(func() { close(finish) })
	select {
	case err := <-retrieved:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not finish")
	}
	assert.Equal(t, 1, conn.quitCall, "a session returned after Close must be closed")
}

func TestPoolCloseWithPendingOperations(t *testing.T) {
	for _, connecting := range []bool{false, true} {
		t.Run(fmt.Sprintf("connecting=%t", connecting), func(t *testing.T) {
			first := &stubFTPConn{}
			second := &stubFTPConn{}
			p := newPool(&Client{cfg: (&config.ServerFTP{}).GetDefaults(), ftp: first})
			session, err := p.acquire()
			require.NoError(t, err)
			dialStarted := make(chan struct{})
			finishDial := make(chan struct{})
			if connecting {
				p.connectFunc = func() (*Client, error) {
					close(dialStarted)
					<-finishDial
					return &Client{ftp: second}, nil
				}
			} else {
				p.limited = true
			}
			acquired := make(chan error, 1)
			go func() {
				_, err := p.acquire()
				acquired <- err
			}()
			if connecting {
				select {
				case <-dialStarted:
				case <-time.After(5 * time.Second):
					t.Fatal("connection attempt did not start")
				}
			}
			closed := make(chan error, 1)
			go func() { closed <- p.Close() }()
			select {
			case err := <-closed:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("Close waited for a borrowed session or pending connection")
			}
			p.release(session)
			if connecting {
				close(finishDial)
			}
			select {
			case err := <-acquired:
				require.ErrorIs(t, err, net.ErrClosed)
			case <-time.After(5 * time.Second):
				t.Fatal("waiting operation did not stop after Close")
			}
			assert.Equal(t, 1, first.quitCall)
			if connecting {
				assert.Equal(t, 1, second.quitCall)
			}
		})
	}
}
