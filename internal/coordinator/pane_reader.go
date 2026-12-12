package coordinator

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/agentkind"
	"github.com/0cv/herdr-mobile-relay/internal/backend"
	"github.com/0cv/herdr-mobile-relay/internal/herdr"
	"github.com/0cv/herdr-mobile-relay/internal/history"
)

type paneRead struct {
	done      chan struct{}
	result    PaneReadResult
	err       error
	followers int
}

// PaneCaptureRequest describes the Herdr read behind one pane frame.
type PaneCaptureRequest struct {
	PaneID          string
	Lines           int
	Format          string
	Resized         bool
	Physical        bool
	Agent           *AgentState
	Generation      int64
	ContentRevision int64
	Background      bool
}

type PaneReadCapture struct {
	Sequence        uint64
	TerminalID      string
	Generation      int64
	Admitted        bool
	Snapshot        history.SnapshotContext
	PendingSequence uint64
}

type PaneReadResult struct {
	Read     herdr.PaneRead
	Response map[string]any
	Capture  PaneReadCapture
	Composed bool
}

type PaneReadOptions struct {
	Physical        bool
	SourceRevision  uint64
	FollowerJoined  func()
	ResizedRecently func() bool
	Execute         func(context.Context, PaneCaptureRequest, func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error)
}

type paneReader struct {
	herdr backend.Backend
	state *State
	mu    sync.Mutex
	reads map[string]*paneRead
}

func capPaneContentLines(content []byte, limit int) []byte {
	if limit < 1 || len(content) == 0 {
		return content
	}
	end := len(content)
	if content[end-1] == '\n' {
		end--
	}
	remaining := limit
	for index := end - 1; index >= 0; index-- {
		if content[index] != '\n' {
			continue
		}
		remaining--
		if remaining == 0 {
			return content[index+1:]
		}
	}
	return content
}

// readForDisplay returns physical rows ("recent") for every ansi display read:
// the visible screen alone loses rows that scroll past between watch polls,
// and the Resize Session baseline must share row semantics with the resized
// frames so the trailing desktop screen — including agent chrome — can be cut
// by exact row count. Claude keeps logical lines ("recent-unwrapped") because
// its alternate-screen history merge depends on them.
func (r *paneReader) readForDisplay(
	ctx context.Context,
	paneID string,
	lines int,
	format string,
	resized bool,
) (herdr.PaneRead, error) {
	// A non-ansi read is the only shape Herdr can serve by harvesting
	// scrollback through the agent's mouse-scroll interface: asking "recent"
	// or "recent-unwrapped" in text format for more lines than the pane's
	// viewport holds makes Herdr scroll the operator's real pane up and snap
	// it back, once per read. Only "visible" cannot trigger the harvest.
	if format != "ansi" {
		return r.herdr.ReadPaneVisible(ctx, paneID, lines, format)
	}
	if !resized {
		if agent, ok := r.state.Agent(paneID); ok && agentkind.Of(agent.Agent) == agentkind.Claude {
			return r.herdr.ReadPane(ctx, paneID, lines, format)
		}
	}
	return r.herdr.ReadPaneRecent(ctx, paneID, lines, format)
}

type PaneReadRequest struct {
	PaneID      string
	RequestID   string
	Format      string
	Lines       int
	Columns     int
	Rows        int
	Acknowledge bool
}

func (r *paneReader) read(ctx context.Context, request PaneReadRequest, options PaneReadOptions) (map[string]any, PaneReadCapture) {
	paneID := request.PaneID
	if paneID == "" {
		return map[string]any{"type": "pane_content", "pane_id": "", "content": "", "format": "text"}, PaneReadCapture{}
	}
	lines := min(history.MaxLines, max(1, request.Lines))
	format := request.Format
	if format != "ansi" {
		format = "text"
	}
	terminalColumns := max(0, request.Columns)
	readCtx, cancel := context.WithTimeout(ctx, commandDeadline)
	defer cancel()
	generation := r.state.Generation(paneID)
	revision := r.state.ContentRevision(paneID)
	agent, _ := r.state.Agent(paneID)
	capture := PaneCaptureRequest{PaneID: paneID, Lines: lines, Format: format, Resized: terminalColumns > 0,
		Physical: options.Physical && format == "ansi", Agent: agent, Generation: generation, ContentRevision: revision}
	key := fmt.Sprintf("%s\x00%d\x00%s\x00%d\x00%d\x00%s", paneID, lines, format, terminalColumns, generation, request.RequestID)
	if capture.Physical {
		capture.Lines = history.PhysicalCaptureLines
		terminalID := ""
		if agent != nil {
			terminalID = agent.TerminalID
		}
		key = fmt.Sprintf("physical\x00%s\x00%s\x00%d\x00%d\x00%d\x00%s\x00%s", paneID, terminalID, generation, options.SourceRevision, capture.Lines, format, request.RequestID)
	}
	r.mu.Lock()
	call := r.reads[key]
	owner := call == nil
	if owner {
		call = &paneRead{done: make(chan struct{})}
		r.reads[key] = call
	} else {
		call.followers++
	}
	r.mu.Unlock()
	if !owner && options.FollowerJoined != nil {
		options.FollowerJoined()
	}
	if owner {
		executeRead := func(ctx context.Context, capture PaneCaptureRequest) (herdr.PaneRead, error) {
			if capture.Physical {
				return r.herdr.ReadPaneRecent(ctx, capture.PaneID, capture.Lines, capture.Format)
			}
			return r.readForDisplay(ctx, capture.PaneID, capture.Lines, capture.Format, capture.Resized)
		}
		if options.Execute != nil {
			call.result, call.err = options.Execute(readCtx, capture, executeRead)
		} else {
			call.result.Read, call.err = executeRead(readCtx, capture)
		}
		r.mu.Lock()
		delete(r.reads, key)
		close(call.done)
		r.mu.Unlock()
	} else {
		select {
		case <-call.done:
		case <-readCtx.Done():
			return map[string]any{"type": "pane_content", "pane_id": paneID, "content": "", "format": format, "error": "Unable to read the agent pane"}, PaneReadCapture{}
		}
	}
	failed := func(text string) (map[string]any, PaneReadCapture) {
		return map[string]any{"type": "pane_content", "pane_id": paneID, "content": "", "format": format, "error": text}, call.result.Capture
	}
	if call.err != nil {
		return failed("Unable to read the agent pane")
	}
	if r.state.Generation(paneID) != generation {
		return failed("The agent pane was replaced while it was being read")
	}
	if r.state.ContentRevision(paneID) != revision {
		return failed("The agent state changed while the pane was being read")
	}
	read := call.result.Read
	response := make(map[string]any)
	for key, value := range call.result.Response {
		response[key] = value
	}
	content := string(read.Content)
	if composed, ok := response["content"].(string); ok {
		content = composed
	}
	limited := content
	if call.result.Capture.Admitted || call.result.Composed {
		limited, _ = history.LimitSnapshotContent(content, lines)
	} else {
		limited = string(capPaneContentLines([]byte(content), lines))
	}
	response["type"], response["pane_id"], response["content"] = "pane_content", paneID, limited
	response["format"], response["viewport_only"] = format, terminalColumns > 0
	if terminalColumns > 0 && options.ResizedRecently != nil && options.ResizedRecently() {
		response["resize_settling"] = true
	}
	response["truncated"] = read.Truncated || len(limited) != len(content)
	if _, ok := response["interaction"]; !ok {
		response["interaction"] = nil
	}
	if terminalRows := request.Rows; terminalRows > 0 {
		response["viewport_rows"] = terminalRows
	}
	return response, call.result.Capture
}

func (r *paneReader) probe(ctx context.Context, request PaneReadRequest) map[string]any {
	paneID := request.PaneID
	format := request.Format
	if format != "ansi" {
		format = "text"
	}
	if paneID == "" {
		return map[string]any{"type": "pane_probe", "pane_id": "", "format": format, "error": "Unable to read the agent pane"}
	}
	const lines = 500
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	generation := r.state.Generation(paneID)
	contentRevision := r.state.ContentRevision(paneID)
	content, err := r.herdr.ProbePaneVisible(readCtx, paneID, lines, format)
	if err != nil {
		return map[string]any{"type": "pane_probe", "pane_id": paneID, "format": format, "error": "Unable to read the agent pane"}
	}
	if r.state.Generation(paneID) != generation || r.state.ContentRevision(paneID) != contentRevision {
		return map[string]any{"type": "pane_probe", "pane_id": paneID, "format": format, "error": "The agent pane changed while it was being read"}
	}
	return map[string]any{"type": "pane_probe", "pane_id": paneID, "content": string(content), "format": format}
}
