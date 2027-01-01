package coordinator

// Regression tests for the §10.3 stale-status pin and approval-ledger handling
// across dispatched_unknown outcomes. Each asserts the observable invariant,
// independent of the fix mechanism.
// Helpers testLogger/ts live in safety_test.go.

import (
	"context"
	"path/filepath"
	"reflect"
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

			// Back at its first width, the dialog has the refused answer's fingerprint again.
			client.setHook("ReadPane", nil)
			client.update(func(b *fakeBackend) { b.contents["pane-1"] = approvalPane })
			commitApproval(state, "pane-1")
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

// Claude Code can show the next dialog in the screen update that removes the
// answered one, so both share one blocked event.
func TestNextDialogOfABlockedEventTakesItsOwnAnswer(t *testing.T) {
	client := newFakeBackend()
	state := NewState(testLogger())
	d := newTestDispatcher(t, client, state)
	phases := make(chan string, 4)
	d.SetBroadcast(func(message any) {
		if result, ok := message.(map[string]any); ok && result["type"] == "command_result" {
			phases <- result["phase"].(string)
		}
	})
	show := func(name string) *AgentState {
		screen := liveFixture(t, name)
		client.update(func(b *fakeBackend) { b.contents["pane-1"] = screen })
		commitApprovalScreen(state, "pane-1", "claude", screen)
		agent, _ := state.Agent("pane-1")
		return agent
	}

	first := show("claude-tool-approval-first")
	if result := d.Handle(t.Context(), probeResponse(first, 0)); !result.OK {
		t.Fatalf("first answer = %+v", result)
	}
	if again := d.Handle(t.Context(), probeResponse(first, 2)); again.OK || again.Error != "A different response was already submitted" {
		t.Fatalf("other answer to the answered dialog = %+v, want a conflict", again)
	}

	second := show("claude-tool-approval-second")
	if second.BlockedEventID != first.BlockedEventID {
		t.Fatalf("event ID changed from %q to %q", first.BlockedEventID, second.BlockedEventID)
	}
	select {
	case phase := <-phases:
		if phase != "confirmed" {
			t.Fatalf("first answer ended as %q, want confirmed", phase)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first answer was not confirmed by the next dialog")
	}
	for range 2 {
		if result := d.Handle(t.Context(), probeResponse(second, 2)); !result.OK {
			t.Fatalf("answer to the next dialog = %+v", result)
		}
	}
	var keys []any
	for _, call := range client.callsTo("SendKeys") {
		keys = append(keys, call.Args[1])
	}
	if want := []any{[]string{"Enter"}, []string{"Down", "Down", "Enter"}}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
}
