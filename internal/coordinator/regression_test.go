package coordinator

// Regression tests for the §10.3 stale-status pin and approval-ledger handling
// across dispatched_unknown outcomes. Each asserts the observable invariant,
// independent of the fix mechanism.
// Helpers testLogger/ts live in safety_test.go.

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/activity"
	"github.com/0cv/herdr-mobile-relay/internal/herdr"
	"github.com/0cv/herdr-mobile-relay/internal/protocol"
	"github.com/0cv/herdr-mobile-relay/internal/question/testfixture"
)

func TestTransitionActivityPreservesExtract(t *testing.T) {
	state := NewState(testLogger())
	state.CommitInventory([]*AgentState{{PaneID: "p1", Status: "working"}}, state.RevisionCounter())
	state.CommitEvent("p1", "blocked", ts())
	cache := filepath.Join(t.TempDir(), "cache")
	journal, err := activity.OpenJournal(cache)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := NewDispatcher(nil, state, journal, testLogger())
	t.Cleanup(func() {
		_ = dispatcher.Close(context.Background())
	})
	revision := state.Revision("p1")
	if !dispatcher.RecordTransitionActivity(TransitionActivity{
		Kind:           "blocked",
		Status:         "attention",
		Summary:        "git push",
		StoredSummary:  "Agent needs approval",
		PaneID:         "p1",
		ExpectedStatus: "blocked",
		Revision:       revision,
		Details:        map[string]any{"event_id": "event-1"},
		Agent:          "Claude",
		Project:        "project",
		Host:           "host",
		Session:        "session",
		Extract:        "Allow command?\n$ git push",
	}) {
		t.Fatal("current transition activity was not committed")
	}
	recent := journal.Recent(1)
	if len(recent) != 1 || recent[0].Summary != "git push" ||
		recent[0].Extract != "Allow command?\n$ git push" {
		t.Fatalf("transition activity = %+v", recent)
	}
	reopened, err := activity.OpenJournal(cache)
	if err != nil {
		t.Fatal(err)
	}
	if stored := reopened.Recent(1); len(stored) != 1 || stored[0].Summary != "Agent needs approval" || stored[0].Extract != "" {
		t.Fatalf("stored transition activity = %+v, want the label without agent text", stored)
	}
}

// §10.3: a UDP event must not pin a pane's status indefinitely. Once fresh
// inventory polls (which necessarily started after the event) consistently
// report a different status, the poll is authoritative and must win. The
// current sticky eventTouched flag preserves the event's status until an
// inventory happens to report that exact status, so it stays stuck.
func TestEventDoesNotPinStaleStatus(t *testing.T) {
	s := NewState(testLogger())

	s.CommitInventory([]*AgentState{{PaneID: "p1", Status: "working"}}, s.RevisionCounter())

	// A UDP event reports "blocked" (e.g. a status hook).
	s.CommitEvent("p1", "blocked", ts())

	// The agent then diverges — resumed working after being answered directly
	// in the terminal — and no follow-up event fires. Several fresh polls, all
	// of which began after the event, agree the agent is working.
	for i := 0; i < 3; i++ {
		s.CommitInventory([]*AgentState{{PaneID: "p1", Status: "working"}}, s.RevisionCounter())
	}

	if got := s.DisplayedStatus("p1"); got != "working" {
		t.Fatalf("event pinned a stale status: DisplayedStatus = %q, want %q "+
			"(§10.3 must be poll-lifetime-bounded — a poll that started after the "+
			"event is authoritative; the sticky eventTouched flag pins it forever)",
			got, "working")
	}
}

// §9.6 / §16.7: after a dispatched_unknown outcome the approval keys MAY have
// been sent, so the ledger entry must be retained to block a retry. The current
// handler deletes the claim on any error, so a retry re-dispatches — the double
// execution the ledger exists to prevent.
func TestRetryAfterDispatchedUnknownDoesNotRedispatch(t *testing.T) {
	client := newFakeBackend()
	client.contents["pane-1"] = approvalPane
	client.setHook("SendKeys", func(ctx context.Context, _ fakeCall) error {
		<-ctx.Done()
		return &herdr.OutcomeError{Started: true, Err: ctx.Err()}
	})
	d := newTestDispatcher(t, client, NewState(testLogger()))
	commitApproval(d.state, "pane-1")
	eventID := blockedEventID(t, d, "pane-1")
	fingerprint, choice := approvalIdentity(t, d, "pane-1", 0)

	approve := func() *CommandResult {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		return d.Handle(ctx, protocol.Inbound{
			Type:                "respond",
			RequestID:           "r1",
			PaneID:              "pane-1",
			EventID:             eventID,
			ApprovalFingerprint: fingerprint,
			Choice:              choice,
			Index:               intPtr(0),
			Total:               intPtr(2),
		})
	}

	first := approve()
	if first.Phase != "dispatched_unknown" {
		t.Fatalf("precondition failed: first approval phase = %q, want dispatched_unknown", first.Phase)
	}

	// The client retries the same (pane, event_id, index) after the uncertain outcome.
	_ = approve()

	if sends := client.callsTo("SendKeys"); len(sends) != 1 {
		t.Fatalf("approval re-dispatched after dispatched_unknown: %d SendKeys calls, want 1 "+
			"(the ledger must retain the claim on an uncertain dispatch to block retry)\ncalls: %+v",
			len(sends), client.recorded())
	}
}

// Resizing the pane wraps the same dialog again: its fingerprint changes, its
// event ID does not.
func TestRefusedApprovalCanBeAnsweredAgain(t *testing.T) {
	narrowPane := testfixture.ReplaceRow(t, approvalPane, "$ make check", "$ make\n  check")
	wrapStored := func(_ *fakeBackend, state *State) error {
		commitApprovalScreen(state, "pane-1", "codex", narrowPane)
		return nil
	}
	for name, test := range map[string]struct {
		queued bool // change runs before the read instead of during it
		change func(*fakeBackend, *State) error
		want   string
		polls  int
	}{
		"the stored dialog changed in the queue":    {true, wrapStored, "This approval request is no longer current", 1},
		"the stored dialog changed during the read": {false, wrapStored, "This approval request is no longer current", 1},
		"the dialog was wrapped again": {false, func(client *fakeBackend, _ *State) error {
			client.update(func(b *fakeBackend) { b.contents["pane-1"] = narrowPane })
			return nil
		}, "Approval choices are no longer available", 1},
		"the read timed out": {false, func(*fakeBackend, *State) error {
			return startedFailure("read timed out")
		}, notSentRetrySafe, 0},
		"Herdr refused the read": {false, func(*fakeBackend, *State) error {
			return refusalByCode("protocol_mismatch")
		}, herdr.RefusalMessage("protocol_mismatch"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			client := newFakeBackend()
			client.contents["pane-1"] = approvalPane
			state := NewState(testLogger())
			d := newTestDispatcher(t, client, state)
			polls := 0
			d.SetWakePoll(func() { polls++ })
			commitApproval(state, "pane-1")
			eventID := blockedEventID(t, d, "pane-1")
			answer := func(index int) protocol.Inbound {
				agent, _ := state.Agent("pane-1")
				return probeResponse(agent, index)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			gate := newReleaseGate()
			go d.scheduler.Execute(ctx, ScheduleOptions{Command: Command{
				PaneID: "pane-1", Deadline: time.Now().Add(10 * time.Second),
			}, PaneGeneration: state.Generation("pane-1")}, EffectFunc(func(ctx context.Context, _ WorkerToken) EffectResult {
				_ = gate.hook(nil)(ctx, fakeCall{})
				return EffectResult{}
			}))
			select {
			case <-gate.entered:
			case <-ctx.Done():
				t.Fatal("the pane was not held: ", ctx.Err())
			}
			first := d.HandleAdmitted(t.Context(), answer(0), func() {
				if test.queued {
					_ = test.change(client, state)
				} else {
					client.setHook("ReadPane", func(context.Context, fakeCall) error { return test.change(client, state) })
				}
				gate.open()
			})
			if first.OK || first.Phase != "not_started" || first.Error != test.want {
				t.Fatalf("first answer = %+v, want not_started with %q", first, test.want)
			}
			if sends := client.callsTo("SendKeys"); len(sends) != 0 {
				t.Fatalf("refused answer sent keys: %+v", sends)
			}
			if reads := client.count("ReadPane"); (reads == 0) != test.queued {
				t.Fatalf("pane reads = %d, queued change = %v", reads, test.queued)
			}
			if polls != test.polls {
				t.Fatalf("polls after the refusal = %d, want %d", polls, test.polls)
			}

			client.setHook("ReadPane", nil)
			client.update(func(b *fakeBackend) { b.contents["pane-1"] = narrowPane })
			commitApprovalScreen(state, "pane-1", "codex", narrowPane)
			if current := blockedEventID(t, d, "pane-1"); current != eventID {
				t.Fatalf("event ID changed from %q to %q", eventID, current)
			}
			if second := d.Handle(t.Context(), answer(1)); !second.OK {
				t.Fatalf("corrected answer = %+v, want it accepted", second)
			}
			if sends := client.callsTo("SendKeys"); len(sends) != 1 {
				t.Fatalf("corrected answer sent %d times, want 1: %+v", len(sends), sends)
			}
		})
	}
}

// showClaudeApproval puts a screen on the pane and polls it.
func showClaudeApproval(client *fakeBackend, state *State, screen string) *AgentState {
	client.update(func(b *fakeBackend) { b.contents["pane-1"] = screen })
	commitApprovalScreen(state, "pane-1", "claude", screen)
	agent, _ := state.Agent("pane-1")
	return agent
}

// Claude Code can show the next dialog of its queue in the screen update that removes
// the answered one, so the pane has no other status between them.
func TestNextApprovalOfAQueueTakesItsOwnAnswer(t *testing.T) {
	client := newFakeBackend()
	state := NewState(testLogger())
	d := newTestDispatcher(t, client, state)
	results := make(chan map[string]any, 4)
	d.SetBroadcast(func(message any) {
		if result, ok := message.(map[string]any); ok && result["type"] == "command_result" {
			results <- result
		}
	})
	first := showClaudeApproval(client, state, liveFixture(t, "claude-tool-approval-first"))
	old := probeResponse(first, 0)
	old.RequestID = "first"
	if result := d.Handle(t.Context(), old); !result.OK {
		t.Fatalf("first answer = %+v", result)
	}
	second := showClaudeApproval(client, state, liveFixture(t, "claude-tool-approval-second"))
	if second.BlockedEventID == first.BlockedEventID {
		t.Fatal("the next approval has the event ID of the answered one")
	}
	if late := d.Handle(t.Context(), old); late.OK {
		t.Fatalf("late answer to the first approval = %+v, want a refusal", late)
	}
	next := probeResponse(second, 2)
	next.RequestID = "second"
	for range 2 {
		if result := d.Handle(t.Context(), next); !result.OK {
			t.Fatalf("answer to the next approval = %+v", result)
		}
	}
	var keys []any
	for _, call := range client.callsTo("SendKeys") {
		keys = append(keys, call.Args[1])
	}
	if want := []any{[]string{"Enter"}, []string{"Down", "Down", "Enter"}}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	select {
	case result := <-results:
		if result["request_id"] != "first" || result["phase"] != "confirmed" {
			t.Fatalf("first result = %+v, want the first answer confirmed", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the next approval did not confirm the first answer")
	}
}

// A redraw proves no progress: the agent may not have read the first key yet, and a
// second one could answer the next request.
func TestRedrawnApprovalTakesNoSecondKey(t *testing.T) {
	first, second := liveFixture(t, "claude-tool-approval-first"), liveFixture(t, "claude-tool-approval-second")
	redraw := func(frame, text, replacement string) string {
		changed := strings.Replace(frame, text, replacement, 1)
		if changed == frame {
			t.Fatalf("fixture has no %q", text)
		}
		return changed
	}
	for name, tc := range map[string]struct {
		shown, redrawn string
		same           bool
	}{
		"longer queue":      {first, redraw(first, "1 of 2", "1 of 3"), true},
		"number comes late": {redraw(first, "1 of 2", "      "), first, true},
		"number goes away":  {second, redraw(second, "2 of 2", "      "), false},
		"another wrap":      {first, redraw(first, "confirm to be safe.", "confirm\n │ to be safe."), false},
	} {
		for _, uncertain := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, uncertain send %t", name, uncertain), func(t *testing.T) {
				client := newFakeBackend()
				state := NewState(testLogger())
				d := newTestDispatcher(t, client, state)
				if uncertain {
					client.setHook("SendKeys", func(context.Context, fakeCall) error {
						return &herdr.OutcomeError{Started: true, Err: context.DeadlineExceeded}
					})
				}
				shown := showClaudeApproval(client, state, tc.shown)
				if result := d.Handle(t.Context(), probeResponse(shown, 0)); result.OK == uncertain {
					t.Fatalf("first answer = %+v", result)
				}
				redrawn := showClaudeApproval(client, state, tc.redrawn)
				if same := redrawn.ApprovalFingerprint == shown.ApprovalFingerprint; same != tc.same {
					t.Fatalf("the redraw keeps the fingerprint: %t, want %t", same, tc.same)
				}
				if redrawn.BlockedEventID != shown.BlockedEventID {
					t.Fatal("the redraw started a new blocked event")
				}
				// The same dialog gets the stored result of its answer, another one a refusal.
				if result := d.Handle(t.Context(), probeResponse(redrawn, 0)); result.OK != (tc.same && !uncertain) {
					t.Fatalf("answer after the redraw = %+v", result)
				}
				if sends := client.callsTo("SendKeys"); len(sends) != 1 {
					t.Fatalf("the approval got %d key sends, want 1: %+v", len(sends), sends)
				}
			})
		}
	}
}

// A poll read "2 of 2", and the agent went on to a new queue before the poll was stored.
func TestOlderReadDoesNotFollowAnApprovalQueue(t *testing.T) {
	state := NewState(testLogger())
	commit := func(position int, base int64) *AgentState {
		state.CommitInventory([]*AgentState{{PaneID: "pane-1", Agent: "claude", Status: "blocked", ApprovalPosition: position,
			AttentionKind: "approval", Command: fmt.Sprint("request ", position)}}, base)
		agent, _ := state.Agent("pane-1")
		return agent
	}
	commit(1, state.RevisionCounter())
	base := state.RevisionCounter()
	state.CommitEvent("pane-1", "working", 1)
	state.CommitEvent("pane-1", "blocked", 2)
	current := commit(1, state.RevisionCounter())
	if got := commit(2, base); got.BlockedEventID != current.BlockedEventID || got.Command != current.Command {
		t.Fatalf("an older read replaced the open approval: %+v", got)
	}
	if got := commit(2, state.RevisionCounter()); got.BlockedEventID == current.BlockedEventID {
		t.Fatal("the next approval of the new queue has the event of the first one")
	}
}

// Position 0 is a screen that could not be read as an approval.
func TestOnlyAHigherApprovalPositionStartsANewEvent(t *testing.T) {
	state := NewState(testLogger())
	event := ""
	for step, next := range []struct {
		position int
		newEvent bool
	}{{0, true}, {2, false}, {2, false}, {0, false}, {1, false}, {0, false}, {3, true}, {1, false}} {
		state.CommitInventory([]*AgentState{{PaneID: "pane-1", Agent: "claude", Status: "blocked", ApprovalPosition: next.position}}, state.RevisionCounter())
		agent, _ := state.Agent("pane-1")
		if (agent.BlockedEventID != event) != next.newEvent {
			t.Fatalf("step %d, position %d: new event = %t, want %t", step, next.position, !next.newEvent, next.newEvent)
		}
		event = agent.BlockedEventID
	}
}
