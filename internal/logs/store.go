package logs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RetentionPolicy configures automatic cleanup of compressed job logs on disk.
type RetentionPolicy struct {
	MaxJobsPerFile int
	MaxDays        int
	MaxTotalBytes  int64
}

// Entry represents a compressed log file on disk for a single job.
type Entry struct {
	JobID     string
	RelPath   string
	SizeBytes int64
	ModTime   time.Time
}

// Store manages compressed FFmpeg & orchestration log files on disk.
type Store struct {
	rootDir string
}

// NewStore creates a log store rooted at rootDir.
func NewStore(rootDir string) (*Store, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("create logs dir: %w", err)
	}
	return &Store{rootDir: rootDir}, nil
}

// CollapseProgress normalizes carriage-return (\r) progress spam from FFmpeg stderr.
// Non-progress lines are preserved verbatim; consecutive \r progress lines are sampled
// every sampleInterval lines, always keeping the first and last line in a run.
func CollapseProgress(raw string, sampleInterval int) string {
	if sampleInterval <= 0 {
		sampleInterval = 20
	}

	var out strings.Builder
	// Split on \n first, then handle \r updates within each line.
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for _, line := range lines {
		if !strings.ContainsRune(line, '\r') {
			out.WriteString(line)
			out.WriteByte('\n')
			continue
		}

		segments := strings.Split(line, "\r")
		nonEmpty := make([]string, 0, len(segments))
		for _, seg := range segments {
			if strings.TrimSpace(seg) != "" {
				nonEmpty = append(nonEmpty, seg)
			}
		}
		if len(nonEmpty) == 0 {
			continue
		}
		for i, seg := range nonEmpty {
			isFirst := i == 0
			isLast := i == len(nonEmpty)-1
			if isFirst || isLast || i%sampleInterval == 0 {
				out.WriteString(seg)
				out.WriteByte('\n')
			}
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

// WriteJobLog collapses progress spam, compresses content with gzip, and writes it to disk.
// Returns the relative path (from rootDir) and compressed byte size.
func (s *Store) WriteJobLog(jobID string, rawContent string) (relPath string, sizeBytes int64, err error) {
	if jobID == "" {
		return "", 0, fmt.Errorf("jobID cannot be empty")
	}

	collapsed := CollapseProgress(rawContent, 20)
	relPath = fmt.Sprintf("%s.log.gz", jobID)
	fullPath := filepath.Join(s.rootDir, relPath)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte(collapsed)); err != nil {
		_ = gz.Close()
		return "", 0, fmt.Errorf("compress log: %w", err)
	}
	if err := gz.Close(); err != nil {
		return "", 0, fmt.Errorf("finalize gzip log: %w", err)
	}

	if err := os.WriteFile(fullPath, buf.Bytes(), 0o644); err != nil {
		return "", 0, fmt.Errorf("write log file: %w", err)
	}
	return relPath, int64(buf.Len()), nil
}

// ReadJobLog reads and decompresses the log file at relPath.
func (s *Store) ReadJobLog(relPath string) (string, error) {
	if relPath == "" {
		return "", os.ErrNotExist
	}
	clean := filepath.Clean(relPath)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid relative log path: %s", relPath)
	}

	f, err := os.Open(filepath.Join(s.rootDir, clean))
	if err != nil {
		return "", err
	}
	defer f.Close()

	gz, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return "", fmt.Errorf("open gzip reader: %w", err)
	}
	defer gz.Close()

	data, err := io.ReadAll(gz)
	if err != nil {
		return "", fmt.Errorf("decompress log: %w", err)
	}
	return string(data), nil
}

// Prune removes log files exceeding MaxDays or MaxTotalBytes (oldest first),
// returning the list of deleted relative paths so SQLite metadata can be updated.
func (s *Store) Prune(policy RetentionPolicy, now time.Time) ([]string, error) {
	entries, err := s.listEntries()
	if err != nil {
		return nil, err
	}

	// Sort oldest first so we prune oldest logs first.
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ModTime.Before(entries[j].ModTime)
	})

	var deleted []string
	var totalBytes int64
	remaining := make([]Entry, 0, len(entries))

	cutoff := time.Time{}
	if policy.MaxDays > 0 {
		cutoff = now.Add(-time.Duration(policy.MaxDays) * 24 * time.Hour)
	}

	for _, e := range entries {
		if !cutoff.IsZero() && e.ModTime.Before(cutoff) {
			if err := os.Remove(filepath.Join(s.rootDir, e.RelPath)); err == nil || os.IsNotExist(err) {
				deleted = append(deleted, e.RelPath)
				continue
			}
		}
		totalBytes += e.SizeBytes
		remaining = append(remaining, e)
	}

	if policy.MaxTotalBytes > 0 && totalBytes > policy.MaxTotalBytes {
		for _, e := range remaining {
			if totalBytes <= policy.MaxTotalBytes {
				break
			}
			if err := os.Remove(filepath.Join(s.rootDir, e.RelPath)); err == nil || os.IsNotExist(err) {
				deleted = append(deleted, e.RelPath)
				totalBytes -= e.SizeBytes
			}
		}
	}

	return deleted, nil
}

// DeleteLog removes a specific log file by relative path.
func (s *Store) DeleteLog(relPath string) error {
	if relPath == "" {
		return nil
	}
	err := os.Remove(filepath.Join(s.rootDir, filepath.Clean(relPath)))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s *Store) listEntries() ([]Entry, error) {
	dirEntries, err := os.ReadDir(s.rootDir)
	if err != nil {
		return nil, fmt.Errorf("read logs dir: %w", err)
	}
	var out []Entry
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".log.gz") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, Entry{
			JobID:     strings.TrimSuffix(de.Name(), ".log.gz"),
			RelPath:   de.Name(),
			SizeBytes: info.Size(),
			ModTime:   info.ModTime(),
		})
	}
	return out, nil
}
