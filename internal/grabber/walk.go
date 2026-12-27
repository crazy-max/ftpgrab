package grabber

import (
	"slices"
	"sync"

	"github.com/rs/zerolog/log"
)

// directory is a listed source directory. Its entries keep the server's order.
type directory struct {
	srcdir  string
	destdir string
	entries []entry
}

// entry is either a file or a subdirectory.
type entry struct {
	file File
	dir  *directory
}

// files returns the files of the whole tree in the order of a sequential walk.
func (d *directory) files() []File {
	var files []File
	for _, e := range d.entries {
		if e.dir != nil {
			files = append(files, e.dir.files()...)
		} else {
			files = append(files, e.file)
		}
	}
	return files
}

// subdirs returns the subdirectories with the first one last, as the walk takes
// directories from the end.
func (d *directory) subdirs() []*directory {
	var dirs []*directory
	for _, e := range slices.Backward(d.entries) {
		if e.dir != nil {
			dirs = append(dirs, e.dir)
		}
	}
	return dirs
}

// walk lists a source tree with a fixed number of workers.
type walk struct {
	client  *Client
	base    string
	workers int
	mu      sync.Mutex
	changed *sync.Cond
	pending []*directory // Taken from the end, so the walk goes depth first.
	failed  []*directory // Retried once the other directories are listed.
	active  int
}

// readDir lists a directory and everything below it.
func (c *Client) readDir(base string, srcdir string, destdir string) []File {
	root := &directory{srcdir: srcdir, destdir: destdir}
	// Leave one connection of the limit unused. If every session drops, the
	// server may still count them all, and one more is needed to reconnect.
	w := &walk{client: c, base: base, workers: max(c.config.Concurrency-1, 1)}
	w.changed = sync.NewCond(&w.mu)
	w.run(root)

	// A server may accept fewer simultaneous listings than sessions, so retry the
	// failed directories one at a time before giving up on their files.
	for len(w.failed) > 0 {
		dir := w.failed[0]
		w.failed = w.failed[1:]
		if err := c.listDir(base, dir); err != nil {
			w.logError(dir, err)
			continue
		}
		if dirs := dir.subdirs(); len(dirs) > 0 {
			w.run(dirs...)
		}
	}
	return root.files()
}

func (w *walk) logError(dir *directory, err error) {
	log.Error().Err(err).Str("source", w.base).Msgf("Cannot read directory %s", dir.srcdir)
}

// run lists the given directories and everything below them.
func (w *walk) run(dirs ...*directory) {
	w.pending = dirs
	var workers sync.WaitGroup
	for range w.workers - 1 {
		workers.Go(w.work)
	}
	w.work()
	workers.Wait()
}

func (w *walk) work() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for {
		for len(w.pending) == 0 && w.active > 0 {
			w.changed.Wait()
		}
		if len(w.pending) == 0 {
			return
		}
		dir := w.pending[len(w.pending)-1]
		w.pending = w.pending[:len(w.pending)-1]
		w.active++
		w.mu.Unlock()
		err := w.client.listDir(w.base, dir)
		w.mu.Lock()
		w.active--
		switch {
		case err == nil:
			w.pending = append(w.pending, dir.subdirs()...)
		case w.workers > 1:
			log.Warn().Err(err).Str("dir", dir.srcdir).Msg("Concurrent listing failed, retrying it later")
			w.failed = append(w.failed, dir)
		default:
			w.logError(dir, err)
		}
		w.changed.Broadcast()
	}
}

// listDir lists a single directory.
func (c *Client) listDir(base string, dir *directory) error {
	items, err := c.server.ReadDir(dir.srcdir)
	if err != nil {
		return err
	}
	for _, item := range items {
		dir.entries = append(dir.entries, c.readFile(base, dir.srcdir, dir.destdir, item)...)
	}
	return nil
}
