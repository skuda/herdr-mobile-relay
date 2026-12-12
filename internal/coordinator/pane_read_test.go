package coordinator

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/herdr"
)

func TestPhysicalFlightSharedAcrossReaderLimits(t *testing.T) {
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{{PaneID: "p", TerminalID: "terminal", Agent: "claude", Status: "idle"}}, 0)
	d := NewDispatcher(nil, state, nil, testLogger())
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	opts := PaneReadOptions{Physical: true, SourceRevision: 1,
		Execute: func(ctx context.Context, request PaneCaptureRequest, _ func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error) {
			if request.Lines != 1000 || !request.Physical {
				t.Errorf("capture shape = %+v", request)
			}
			calls.Add(1)
			close(entered)
			<-release
			return PaneReadResult{Read: herdr.PaneRead{Content: []byte(strings.Repeat("row\n", 119) + "row")},
				Response: map[string]any{"content": strings.Repeat("row\n", 119) + "row"}, Capture: PaneReadCapture{Sequence: 7, Admitted: true}}, nil
		}}
	type result struct {
		response map[string]any
		capture  PaneReadCapture
	}
	done := make(chan result, 3)
	read := func(lines int) {
		response, capture := d.HandleReadPaneWithOptions(context.Background(), PaneReadRequest{PaneID: "p", Lines: lines, Format: "ansi"}, opts)
		done <- result{response, capture}
	}
	go read(100)
	<-entered
	go read(500)
	go read(1000)
	deadline := time.Now().Add(time.Second)
	for {
		d.panes.mu.Lock()
		followers := 0
		for _, call := range d.panes.reads {
			followers += call.followers
		}
		d.panes.mu.Unlock()
		if followers == 2 {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("followers did not join physical flight")
		}
		runtime.Gosched()
	}
	close(release)
	lengths := map[int]int{}
	for range 3 {
		r := <-done
		if r.capture.Sequence != 7 || !r.capture.Admitted {
			t.Fatalf("shared capture = %+v", r.capture)
		}
		lengths[strings.Count(r.response["content"].(string), "\n")+1]++
		r.response["private"] = true
	}
	if calls.Load() != 1 || lengths[100] != 1 || lengths[120] != 2 {
		t.Fatalf("calls=%d lengths=%v", calls.Load(), lengths)
	}
}

func TestPaneResponseLimitsComposedAndRawRows(t *testing.T) {
	for _, physical := range []bool{false, true} {
		for _, admitted := range []bool{false, true} {
			for _, tt := range []struct {
				name          string
				content       string
				composed      string
				raw           string
				readTruncated bool
				composedClip  bool
				rawClip       bool
			}{
				{name: "trailing newline at limit", content: "one\ntwo\nthree\n", composed: "two\nthree\n", raw: "one\ntwo\nthree\n", composedClip: true},
				{name: "trailing newline over limit", content: "archive\none\ntwo\nthree\n", composed: "two\nthree\n", raw: "one\ntwo\nthree\n", composedClip: true, rawClip: true},
				{name: "below limit", content: "two\nthree\n", composed: "two\nthree\n", raw: "two\nthree\n"},
				{name: "no trailing newline", content: "one\ntwo\nthree", composed: "one\ntwo\nthree", raw: "one\ntwo\nthree"},
				{name: "upstream truncation", content: "two\nthree\n", composed: "two\nthree\n", raw: "two\nthree\n", readTruncated: true, composedClip: true, rawClip: true},
			} {
				t.Run(fmt.Sprintf("physical=%v/admitted=%v/%s", physical, admitted, tt.name), func(t *testing.T) {
					state := NewState(testLogger())
					state.CommitInventory([]*AgentState{{PaneID: "p", TerminalID: "terminal", Agent: "qoder", Status: "idle"}}, 0)
					d := NewDispatcher(nil, state, nil, testLogger())
					options := PaneReadOptions{Physical: physical,
						Execute: func(context.Context, PaneCaptureRequest, func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error) {
							return PaneReadResult{Read: herdr.PaneRead{Content: []byte(tt.content), Truncated: tt.readTruncated},
								Response: map[string]any{"content": tt.content}, Capture: PaneReadCapture{Admitted: admitted}}, nil
						}}
					response, _ := d.HandleReadPaneWithOptions(context.Background(), PaneReadRequest{PaneID: "p", Lines: 3, Format: "ansi"}, options)
					want, clipped := tt.raw, tt.rawClip
					if admitted {
						want, clipped = tt.composed, tt.composedClip
					}
					if response["content"] != want || response["truncated"] != clipped {
						t.Fatalf("limited response content=%q truncated=%v, want content=%q truncated=%v", response["content"], response["truncated"], want, clipped)
					}
				})
			}
		}
	}
}

func TestSharedReadResizeMetadataRemainsReaderLocal(t *testing.T) {
	for _, ownerLeased := range []bool{false, true} {
		for _, unsafe := range []bool{false, true} {
			t.Run(fmt.Sprintf("ownerLeased=%v/unsafe=%v", ownerLeased, unsafe), func(t *testing.T) {
				state := NewState(testLogger())
				state.CommitInventory([]*AgentState{{PaneID: "p", TerminalID: "terminal", Agent: "claude", Status: "idle"}}, 0)
				d := NewDispatcher(nil, state, nil, testLogger())
				entered, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				t.Cleanup(unblock)
				var reads atomic.Int32
				options := PaneReadOptions{Physical: true, ResizedRecently: func() bool { return true }, FollowerJoined: func() { joined <- struct{}{} },
					Execute: func(context.Context, PaneCaptureRequest, func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error) {
						reads.Add(1)
						close(entered)
						<-release
						return PaneReadResult{Read: herdr.PaneRead{Content: []byte("raw")}, Response: map[string]any{"resize_settling": unsafe}}, nil
					}}
				results := make(chan map[string]any, 2)
				read := func(leased bool, lines int) {
					message := PaneReadRequest{PaneID: "p", Format: "ansi", Lines: lines}
					if leased {
						message.Columns = 40
					}
					response, _ := d.HandleReadPaneWithOptions(context.Background(), message, options)
					results <- response
				}
				go read(ownerLeased, 100)
				select {
				case <-entered:
				case <-time.After(time.Second):
					t.Fatal("owner did not enter")
				}
				go read(!ownerLeased, 500)
				select {
				case <-joined:
				case <-time.After(time.Second):
					t.Fatal("follower did not join")
				}
				unblock()
				for range 2 {
					select {
					case response := <-results:
						want := unsafe || response["viewport_only"] == true
						if got, _ := response["resize_settling"].(bool); got != want {
							t.Fatalf("reader metadata=%+v want settling=%v", response, want)
						}
					case <-time.After(time.Second):
						t.Fatal("shared reader did not finish")
					}
				}
				if reads.Load() != 1 {
					t.Fatalf("underlying reads=%d", reads.Load())
				}
			})
		}
	}
}

func TestSingleFlightFollowerCannotRelabelOlderSnapshot(t *testing.T) {
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{{PaneID: "p", TerminalID: "terminal", Agent: "claude", Status: "idle"}}, 0)
	d := NewDispatcher(nil, state, nil, testLogger())
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	opts := PaneReadOptions{Physical: true, SourceRevision: 1,
		Execute: func(context.Context, PaneCaptureRequest, func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error) {
			calls.Add(1)
			close(entered)
			<-release
			return PaneReadResult{Read: herdr.PaneRead{Content: []byte("old raw page")}, Capture: PaneReadCapture{Sequence: 1, TerminalID: "terminal"}}, nil
		}}
	type result struct {
		response map[string]any
		capture  PaneReadCapture
	}
	done := make(chan result, 2)
	read := func() {
		response, capture := d.HandleReadPaneWithOptions(context.Background(), PaneReadRequest{PaneID: "p", Lines: 100, Format: "ansi"}, opts)
		done <- result{response, capture}
	}
	go read()
	<-entered
	go read()
	deadline := time.Now().Add(time.Second)
	for {
		d.panes.mu.Lock()
		joined := false
		for _, call := range d.panes.reads {
			joined = call.followers == 1
		}
		d.panes.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("follower did not join")
		}
		runtime.Gosched()
	}
	close(release)
	for range 2 {
		result := <-done
		if result.capture.Sequence != 1 || result.capture.Admitted || result.response["content"] != "old raw page" {
			t.Fatalf("relabelled shared result = %+v", result)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("underlying calls=%d", calls.Load())
	}
}

func TestSingleFlightRejectedOrCancelledOwnerDoesNotTransferAdmission(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		state := NewState(testLogger())
		state.CommitInventory([]*AgentState{{PaneID: "p", TerminalID: "terminal", Agent: "claude", Status: "idle"}}, 0)
		d := NewDispatcher(nil, state, nil, testLogger())
		entered, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		opts := PaneReadOptions{Physical: true, Execute: func(ctx context.Context, _ PaneCaptureRequest, _ func(context.Context, PaneCaptureRequest) (herdr.PaneRead, error)) (PaneReadResult, error) {
			sequence := calls.Add(1)
			if sequence == 1 {
				close(entered)
				<-release
			}
			result := PaneReadResult{Read: herdr.PaneRead{Content: []byte("raw")}, Capture: PaneReadCapture{Sequence: uint64(sequence), Admitted: sequence > 1}}
			if cancelled && sequence == 1 {
				return result, context.Canceled
			}
			return result, nil
		}}
		done := make(chan PaneReadCapture, 2)
		read := func() {
			_, capture := d.HandleReadPaneWithOptions(context.Background(), PaneReadRequest{PaneID: "p", Lines: 100, Format: "ansi"}, opts)
			done <- capture
		}
		go read()
		<-entered
		go read()
		deadline := time.Now().Add(time.Second)
		for {
			d.panes.mu.Lock()
			joined := false
			for _, call := range d.panes.reads {
				joined = call.followers == 1
			}
			d.panes.mu.Unlock()
			if joined {
				break
			}
			if time.Now().After(deadline) {
				close(release)
				t.Fatal("follower did not join")
			}
			runtime.Gosched()
		}
		close(release)
		for range 2 {
			if capture := <-done; capture.Admitted || capture.Sequence != 1 {
				t.Fatalf("rejected owner capture = %+v", capture)
			}
		}
		read()
		if capture := <-done; !capture.Admitted || capture.Sequence != 2 {
			t.Fatalf("fresh retry = %+v", capture)
		}
	}
}

func TestHandleReadPaneUsesRecentRowsForResizedPane(t *testing.T) {
	recentLines := make([]string, 120)
	for index := range recentLines {
		recentLines[index] = fmt.Sprintf("recent row %03d", index)
	}
	recent := strings.Join(recentLines, "\n") + "\n"
	client := newFakeBackend()
	client.contents["pane-1"] = recent
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{{PaneID: "pane-1", Agent: "omp", Status: "idle"}}, state.RevisionCounter())
	dispatcher := newTestDispatcher(t, client, state)

	response := dispatcher.HandleReadPane(context.Background(), PaneReadRequest{
		PaneID: "pane-1", Lines: 150, Format: "ansi", Columns: 20, Rows: 46,
	})
	if response["content"] != recent {
		t.Fatalf("pane content has %d lines, want the %d-line recent window",
			strings.Count(response["content"].(string), "\n"),
			len(recentLines),
		)
	}
	if response["viewport_only"] != true {
		t.Fatalf("viewport_only = %#v, want true", response["viewport_only"])
	}
	if response["viewport_rows"] != 46 {
		t.Fatalf("viewport_rows = %#v, want 46", response["viewport_rows"])
	}
	if response["truncated"] != false {
		t.Fatalf("pane truncation = %#v, want false", response["truncated"])
	}
	want := []fakeCall{{Method: "ReadPaneRecent", Args: []any{"pane-1", 150, "ansi"}}}
	if got := client.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pane read did not request the recent resized window: %+v", got)
	}
}

// Display reads serve physical rows so the Resize Session baseline shares row
// semantics with resized frames; only Claude keeps logical lines for its
// alternate-screen history merge. Both apply to ansi reads, the only format
// the app asks for.
func TestHandleReadPaneSourceFollowsAgent(t *testing.T) {
	client := newFakeBackend()
	client.contents["pane-omp"] = "content"
	client.contents["pane-claude"] = "content"
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{
		{PaneID: "pane-omp", Agent: "omp", Status: "idle"},
		{PaneID: "pane-claude", Agent: "claude", Status: "idle"},
	}, state.RevisionCounter())
	dispatcher := newTestDispatcher(t, client, state)

	for _, paneID := range []string{"pane-omp", "pane-claude"} {
		response := dispatcher.HandleReadPane(context.Background(), PaneReadRequest{
			PaneID: paneID, Lines: 100, Format: "ansi",
		})
		if _, failed := response["error"]; failed {
			t.Fatalf("read %s failed: %#v", paneID, response)
		}
	}
	want := []fakeCall{
		{Method: "ReadPaneRecent", Args: []any{"pane-omp", 100, "ansi"}},
		{Method: "ReadPane", Args: []any{"pane-claude", 100, "ansi"}},
	}
	if got := client.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("reads = %+v, want %+v", got, want)
	}
}

// A "recent"/"recent-unwrapped" read in text format above the pane's viewport
// height makes Herdr harvest scrollback through the agent's mouse-scroll
// interface, which visibly scrolls the operator's real pane. No display read
// may reach that path.
func TestTextFormatDisplayReadNeverHarvestsScrollback(t *testing.T) {
	client := newFakeBackend()
	client.contents["pane-omp"] = "content"
	client.contents["pane-claude"] = "content"
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{
		{PaneID: "pane-omp", Agent: "omp", Status: "idle"},
		{PaneID: "pane-claude", Agent: "claude", Status: "idle"},
	}, state.RevisionCounter())
	dispatcher := newTestDispatcher(t, client, state)

	for _, paneID := range []string{"pane-omp", "pane-claude"} {
		for _, columns := range []int{0, 59} {
			response := dispatcher.HandleReadPane(context.Background(), PaneReadRequest{
				PaneID: paneID, Lines: 400, Format: "text", Columns: columns,
			})
			if _, failed := response["error"]; failed {
				t.Fatalf("read %s failed: %#v", paneID, response)
			}
		}
	}
	if client.count("ReadPaneVisible") != 4 || len(client.recorded()) != 4 {
		t.Fatalf("text-format reads did not all use the visible screen: %+v", client.recorded())
	}
}
