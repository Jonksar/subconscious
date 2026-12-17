package subconscious

import (
	"context"
	"os"
	"time"
)

type dashboardTranscriptEntry struct {
	size          int64
	modified      time.Time
	data          transcriptFile
	before, after time.Time
}

// This memo belongs to the dashboard validator only; hooks always read files.
type dashboardTranscriptMemo struct {
	files    map[string]dashboardTranscriptEntry
	readFile func(string) transcriptFile
}

func (memo *dashboardTranscriptMemo) readSteps(root string, from, to time.Time, book priceBook) ([]mainStep, stepCoverage) {
	return memo.readStepsContext(context.Background(), root, from, to, book)
}

func (memo *dashboardTranscriptMemo) readStepsContext(ctx context.Context, root string, from, to time.Time, book priceBook) ([]mainStep, stepCoverage) {
	if memo.files == nil {
		memo.files = map[string]dashboardTranscriptEntry{}
	}
	read := memo.readFile
	if read == nil {
		read = func(path string) transcriptFile { return readTranscriptFileContext(ctx, path) }
	}

	seen := map[string]bool{}
	steps, coverage := readStepsFromContext(ctx, root, from, to, book, func(path string) transcriptFile {
		seen[path] = true
		info, err := os.Stat(path)
		if err != nil {
			delete(memo.files, path)
			return transcriptFile{err: err}
		}
		entry, ok := memo.files[path]
		// The lifetime scan and the rolling scan alternate. Only reread
		// a file if the new window can reach a previously trimmed call.
		needsEarlier := !entry.before.IsZero() && (from.IsZero() || !entry.before.Before(from))
		needsLater := !entry.after.IsZero() && (to.IsZero() || entry.after.Before(to))
		if !ok || entry.size != info.Size() || !entry.modified.Equal(info.ModTime()) || needsEarlier || needsLater {
			entry = dashboardTranscriptEntry{size: info.Size(), modified: info.ModTime(), data: read(path)}
			for i := range entry.data.records {
				if err := ctx.Err(); err != nil {
					return transcriptFile{err: err}
				}
				line := &entry.data.records[i].line
				at := line.Timestamp
				if !at.IsZero() && (!from.IsZero() && at.Before(from) || !to.IsZero() && !at.Before(to)) {
					if !from.IsZero() && at.Before(from) {
						if entry.before.IsZero() || at.After(entry.before) {
							entry.before = at
						}
					} else if entry.after.IsZero() || at.Before(entry.after) {
						entry.after = at
					}
					// Keep IDs and tool uses for cross-file duplicate handling.
					entry.data.records[i].usage = nil
					line.Cwd, line.GitBranch, line.AgentID = "", "", ""
				}
			}
			if entry.data.err == nil {
				memo.files[path] = entry
			} else {
				delete(memo.files, path)
			}
		}
		return entry.data
	})
	for path := range memo.files {
		if !seen[path] {
			delete(memo.files, path)
		}
	}
	return steps, coverage
}
