package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// The byte-moving half of a job: a copy that continues an earlier one, and the
// read that proves it.

// The sizes copying works in.
const (
	mib        = 1 << 20
	chunkBytes = 16 * mib
	// resumeBack is how much of an interrupted copy's end is written again: the
	// end is the part most likely to be incomplete (the script's rule).
	resumeBack = 32 * mib
)

// copier is one file being copied: where from, where to, how big, and who to
// tell how far it got.
type copier struct {
	src, dst string
	size     int64
	chunk    int
	back     int64            // how much of an interrupted copy's end is written again
	guard    func() error     // before every write: is the folder still the job's
	progress func(done int64) // bytes of this file now in place
	paced    func(done int64) // a test's hold on the copy after each chunk; nil otherwise
	resumed  func(from int64) // a test's view of where a continued copy started; nil otherwise
	ctx      context.Context  // a stop ends the copy between two chunks
	openSrc  func(string) (*os.File, error)
}

// run copies src to dst, continuing a copy an earlier job left at dst. The
// caller reads the result back before anything relies on it.
func (c copier) run() error {
	done := int64(0)
	info, err := os.Lstat(c.dst)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("something that is not an unfinished copy is in the way: %s", c.dst)
	case info.Size() <= c.size:
		done = resumeFrom(info.Size(), c.back, c.chunk)
	}
	if c.resumed != nil {
		c.resumed(done)
	}

	src, err := c.openSrc(c.src)
	if err != nil {
		return fmt.Errorf("cannot read the cached file: %w", err)
	}
	defer src.Close()
	// A backup runs beside whatever is being served (docs/specs/BACKUP.md): an
	// hour of model bytes passing through the file cache would push out what
	// the running server keeps there.
	uncached(src)
	if _, err := src.Seek(done, io.SeekStart); err != nil {
		return err
	}

	if err := c.guard(); err != nil {
		return err
	}
	dst, err := os.OpenFile(c.dst, os.O_WRONLY|os.O_CREATE|noFollow, 0o644)
	if err != nil {
		return fmt.Errorf("cannot write the copy: %w", err)
	}
	defer dst.Close()
	uncached(dst)
	if err := dst.Truncate(done); err != nil {
		return fmt.Errorf("cannot continue the copy: %w", err)
	}
	if _, err := dst.Seek(done, io.SeekStart); err != nil {
		return err
	}
	c.progress(done)

	buf := make([]byte, c.chunk)
	for done < c.size {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(src, buf[:min(int64(len(buf)), c.size-done)])
		if err != nil {
			return fmt.Errorf("the cached file ended at %d of %d bytes: %w", done+int64(n), c.size, err)
		}
		if err := c.guard(); err != nil {
			return err
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			return fmt.Errorf("cannot write the copy: %w", err)
		}
		done += int64(n)
		c.progress(done)
		if c.paced != nil {
			c.paced(done)
		}
	}
	if err := flush(dst); err != nil {
		return fmt.Errorf("cannot flush the copy to the backup folder: %w", err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("cannot write the copy: %w", err)
	}
	if got, err := os.Lstat(c.dst); err != nil || got.Size() != c.size {
		return fmt.Errorf("the copy is not %d bytes after writing it", c.size)
	}
	return nil
}

// resumeFrom is where a copy continues one that got to have bytes: back from
// its end, from a whole MiB — a whole chunk, where chunks are smaller.
func resumeFrom(have, back int64, chunk int) int64 {
	align := int64(min(mib, chunk))
	return max(0, have-back) / align * align
}

// readBack is the SHA-256 of a file as the disk holds it: past the file cache
// where the platform lets it ask (uncached), so the bytes compared are the ones
// the share kept and not the ones the write just passed through memory.
func readBack(ctx context.Context, path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return "", fmt.Errorf("cannot read the copy back: %w", err)
	}
	defer file.Close()
	uncached(file)
	return hashReader(ctx, file)
}

// hashFile is the SHA-256 of a cached file, read the ordinary way.
func hashFile(ctx context.Context, open func(string) (*os.File, error), path string) (string, error) {
	file, err := open(path)
	if err != nil {
		return "", fmt.Errorf("cannot read the cached file: %w", err)
	}
	defer file.Close()
	return hashReader(ctx, file)
}

// hashReader hashes what a reader holds, a chunk at a time, stopping between
// two chunks when the job is stopped.
func hashReader(ctx context.Context, r io.Reader) (string, error) {
	digest := sha256.New()
	buf := make([]byte, chunkBytes)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		digest.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(digest.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
