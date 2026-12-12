package app

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/conversation"
	"github.com/0cv/herdr-mobile-relay/internal/coordinator"
	"github.com/0cv/herdr-mobile-relay/internal/herdr"
	"github.com/0cv/herdr-mobile-relay/internal/history"
	"github.com/0cv/herdr-mobile-relay/internal/panesize"
)

type countingHistoryGeometry struct {
	*paneSizeFakes
	pane, process, resolver, open, device, size atomic.Int32
	failSize                                    atomic.Bool
	closes                                      atomic.Int32
}

func (g *countingHistoryGeometry) PaneGet(ctx context.Context, paneID string) (*herdr.Pane, error) {
	g.pane.Add(1)
	return g.paneSizeFakes.PaneGet(ctx, paneID)
}

func (g *countingHistoryGeometry) PaneProcessInfoFresh(ctx context.Context, paneID string) (*herdr.PaneProcessInfo, error) {
	g.process.Add(1)
	return g.paneSizeFakes.PaneProcessInfoFresh(ctx, paneID)
}

func (g *countingHistoryGeometry) TTYPath(ctx context.Context, pid int) (string, error) {
	g.resolver.Add(1)
	return g.paneSizeFakes.TTYPath(ctx, pid)
}

func (g *countingHistoryGeometry) Open(path string) (panesize.Terminal, error) {
	g.open.Add(1)
	return g, nil
}

func (g *countingHistoryGeometry) Device() (uint64, bool, error) {
	g.device.Add(1)
	return g.paneSizeFakes.Device()
}

func (g *countingHistoryGeometry) Size() (panesize.Winsize, error) {
	g.size.Add(1)
	if g.failSize.Load() {
		return panesize.Winsize{}, errors.New("test size unavailable")
	}
	return g.paneSizeFakes.Size()
}

func (g *countingHistoryGeometry) Close() error {
	g.closes.Add(1)
	return nil
}

func TestPhysicalHistoryObservedEligibilityChangeRejectsAdmission(t *testing.T) {
	for _, departure := range []string{"non-Claude", "absent"} {
		t.Run(departure, func(t *testing.T) {
			s, _, _ := countingGeometryServer(t, true)
			request := captureRequest(s, true)
			result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
				if departure == "absent" {
					s.state.CommitInventory(nil, s.state.RevisionCounter())
				} else {
					agent, _ := s.state.Agent("pane-1")
					agent.Agent = "codex"
					s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
				}
				s.syncHistorySnapshot(s.state.InventorySnapshot())
				return herdr.PaneRead{Content: []byte(capturePage("raw departure"))}, nil
			})
			if err != nil || result.Capture.Admitted {
				t.Errorf("observed eligibility change admitted: capture=%+v error=%v", result.Capture, err)
			}
		})
	}
}

func TestHistoryObservedDepartureRetiresPublishedPin(t *testing.T) {
	for _, departure := range []string{"non-Claude", "absent", "non-Claude-during-settling"} {
		t.Run(departure, func(t *testing.T) {
			s, g, _ := countingGeometryServer(t, true)
			if !executeCapture(t, s, capturePage("A", "B", "C"), true).Capture.Admitted {
				t.Fatal("initial physical read refused")
			}
			if departure == "non-Claude-during-settling" {
				if _, _, err := s.paneSizeM.Acquire(context.Background(), "owner", "pane-1", 70, 20); err != nil {
					t.Fatal(err)
				}
			}
			closed := g.closes.Load()
			agent, _ := s.state.Agent("pane-1")
			if departure != "absent" {
				agent.Agent = "codex"
				s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
			} else {
				s.state.CommitInventory(nil, s.state.RevisionCounter())
			}
			s.syncHistorySnapshot(s.state.InventorySnapshot())
			if runtime.GOOS == "linux" && g.closes.Load() != closed+1 {
				t.Error("observed departure did not close the published pin")
			}
			before := g.calls()
			result := executeCapture(t, s, capturePage("raw departure"), false)
			assertNoHistoryGeometryCalls(t, g, before)
			if result.Capture.Admitted || result.Response["content"] != capturePage("raw departure") {
				t.Error("departed agent read admitted history")
			}
		})
	}
}

func (g *countingHistoryGeometry) calls() [6]int32 {
	return [6]int32{g.pane.Load(), g.process.Load(), g.resolver.Load(), g.open.Load(), g.device.Load(), g.size.Load()}
}

func assertNoHistoryGeometryCalls(t *testing.T, g *countingHistoryGeometry, before [6]int32) {
	t.Helper()
	if got := g.calls(); got != before {
		t.Errorf("legacy geometry calls [pane process resolver open device size]=%v, want unchanged %v", got, before)
	}
}

func countingGeometryServer(t *testing.T, leased bool) (*Server, *countingHistoryGeometry, func(time.Duration)) {
	t.Helper()
	s, f, advance := captureServer(t, false)
	g := &countingHistoryGeometry{paneSizeFakes: f}
	s.paneSizeM = panesize.NewManagerWith(g, g, g, s.historyNow, nil)
	if leased {
		if _, _, err := s.paneSizeM.Acquire(context.Background(), "owner", "pane-1", 60, 20); err != nil {
			t.Fatal(err)
		}
		advance(4 * time.Second)
	}
	return s, g, advance
}

func TestLegacyHistoryWritersDoNoReadGeometry(t *testing.T) {
	for _, metric := range []string{"known-zero", "positive", "unknown"} {
		for _, writer := range []string{"owner", "non-owner", "scheduled", "completion"} {
			t.Run(metric+"/"+writer, func(t *testing.T) {
				s, g, _ := countingGeometryServer(t, false)
				agent, _ := s.state.Agent("pane-1")
				if metric == "positive" {
					agent.ScrollMaxOffset = 10
				} else if metric == "unknown" {
					agent.ScrollMetricsKnown = false
				}
				s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
				raw := capturePage("A", "B", "C")
				installPaneReadFixture(t, s, func(context.Context) (string, error) { return raw, nil })
				before := g.calls()
				switch writer {
				case "owner", "non-owner":
					message := coordinator.PaneReadRequest{PaneID: "pane-1", Format: "ansi", Lines: 1000}
					s.applyPaneReadLease(writer, &message)
					response := s.readPaneResponse(context.Background(), message)
					if response["error"] != nil || response["content"] != raw {
						t.Fatalf("legacy display=%+v", response)
					}
				case "scheduled":
					s.historyTasks = newLifecycleTasks(context.Background())
					t.Cleanup(s.historyTasks.Stop)
					s.scheduleHistoryCapture(context.Background(), "pane-1")
					waitHistoryCapture(t, s)
				case "completion":
					if got := s.captureFinishedPane(context.Background(), "pane-1", "claude", "", "", conversation.ProjectContext{}); got != raw {
						t.Fatalf("legacy completion=%q", got)
					}
				}
				assertNoHistoryGeometryCalls(t, g, before)
				if got := s.historyM.Content("pane-1", 0); got != raw {
					t.Errorf("legacy writer did not retain baseline page: %q", got)
				}
			})
		}
	}
}

func TestLegacyHistoryLeasePolicyCycleRejectsWithoutReadGeometry(t *testing.T) {
	for _, cycle := range []string{"off-on", "off-on-off"} {
		t.Run(cycle, func(t *testing.T) {
			s, g, advance := countingGeometryServer(t, false)
			baseline := capturePage("A", "B", "C")
			executeCapture(t, s, baseline, false)
			request := captureRequest(s, false)
			before := g.calls()
			var afterWrites [6]int32
			result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
				assertNoHistoryGeometryCalls(t, g, before)
				if _, _, err := s.paneSizeM.Acquire(context.Background(), "owner", "pane-1", 60, 20); err != nil {
					return herdr.PaneRead{}, err
				}
				if cycle == "off-on-off" {
					if err := s.paneSizeM.Release(context.Background(), "owner", "pane-1", true); err != nil {
						return herdr.PaneRead{}, err
					}
				}
				advance(4 * time.Second)
				afterWrites = g.calls()
				return herdr.PaneRead{Content: []byte(capturePage("B", "C", "D"))}, nil
			})
			assertNoHistoryGeometryCalls(t, g, afterWrites)
			if err != nil || result.Capture.Admitted || s.historyM.Content("pane-1", 0) != baseline {
				t.Errorf("lease policy cycle admitted legacy read: capture=%+v error=%v", result.Capture, err)
			}
			if cycle == "off-on-off" {
				if on, _ := s.physicalHistorySource(captureRequest(s, false).Agent); on {
					t.Error("off-on-off fixture did not finish gate-off")
				}
			}
		})
	}
}

func TestLegacyHistoryRestoreCrossingRejectsWithoutReadGeometry(t *testing.T) {
	s, g, advance := countingGeometryServer(t, true)
	agent, _ := s.state.Agent("pane-1")
	agent.ScrollMaxOffset = 10
	s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
	executeCapture(t, s, capturePage("A", "B", "C"), false)
	before := g.calls()
	var afterWrites [6]int32
	result, err := s.executeHistoryRead(context.Background(), captureRequest(s, false), func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
		assertNoHistoryGeometryCalls(t, g, before)
		if err := s.paneSizeM.Release(context.Background(), "owner", "pane-1", true); err != nil {
			return herdr.PaneRead{}, err
		}
		advance(4 * time.Second)
		afterWrites = g.calls()
		return herdr.PaneRead{Content: []byte(capturePage("B", "C", "D"))}, nil
	})
	assertNoHistoryGeometryCalls(t, g, afterWrites)
	if err != nil || result.Capture.Admitted {
		t.Errorf("legacy restore crossing admitted: capture=%+v error=%v", result.Capture, err)
	}
}

func TestLegacyHistoryLocalResizeCrossingRejectsWithoutReadGeometry(t *testing.T) {
	for _, client := range []string{"owner", "second-client"} {
		t.Run(client, func(t *testing.T) {
			s, g, advance := countingGeometryServer(t, true)
			agent, _ := s.state.Agent("pane-1")
			agent.ScrollMaxOffset = 10
			s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
			baseline := capturePage("A", "B", "C")
			if !executeCapture(t, s, baseline, false).Capture.Admitted {
				t.Fatal("initial legacy read refused")
			}
			pendingDeparture(s, 1)
			pending := s.historyPending["pane-1"]
			acknowledgements := s.historyAcknowledgements
			_, revision := s.paneSizeM.(*panesize.Manager).LeaseHistoryState("pane-1", "terminal-1")
			before := g.calls()
			var afterWrites [6]int32
			request := captureRequest(s, false)
			if request.Resized || request.Background {
				t.Fatal("fixture is not an unresized legacy display read")
			}
			result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
				assertNoHistoryGeometryCalls(t, g, before)
				if _, _, err := s.paneSizeM.Acquire(context.Background(), client, "pane-1", 50, 20); err != nil {
					return herdr.PaneRead{}, err
				}
				advance(panesize.HistorySettleWindow + time.Second)
				afterWrites = g.calls()
				return herdr.PaneRead{Content: []byte(capturePage("B", "C", "D"))}, nil
			})
			assertNoHistoryGeometryCalls(t, g, afterWrites)
			if _, after := s.paneSizeM.(*panesize.Manager).LeaseHistoryState("pane-1", "terminal-1"); after != revision {
				t.Fatal("resize changed the lease lifecycle revision")
			}
			if s.paneSizeM.(*panesize.Manager).HistoryReadUnsafe("pane-1", "terminal-1") {
				t.Fatal("fixture did not leave settling")
			}
			if err != nil || result.Capture.Admitted || s.historyM.Content("pane-1", 0) != baseline {
				t.Errorf("local resize crossing admitted or mutated history: capture=%+v error=%v", result.Capture, err)
			}
			if s.historyPending["pane-1"] != pending || s.historyAcknowledgements != acknowledgements {
				t.Error("local resize crossing acknowledged the pending request")
			}
			if !result.Composed || result.Response["history_retry"] != true || result.Response["content"] != capturePage("A", "B", "C", "D") {
				t.Errorf("local resize crossing lost the preview: composed=%v response=%+v", result.Composed, result.Response)
			}
		})
	}
}

func TestPhysicalHistoryPendingRestoreStillSamplesGeometry(t *testing.T) {
	s, g, advance := countingGeometryServer(t, true)
	g.failSize.Store(true)
	if err := s.paneSizeM.Release(context.Background(), "owner", "pane-1", true); err != nil {
		t.Fatal(err)
	}
	g.failSize.Store(false)
	advance(4 * time.Second)
	if physical, _ := s.physicalHistorySource(captureRequest(s, true).Agent); !physical {
		t.Fatal("pending restore disabled the pane-wide physical gate")
	}
	before := g.calls()
	result := executeCapture(t, s, capturePage("A", "B", "C"), true)
	if !result.Capture.Admitted || result.Capture.Snapshot.ReadSource != history.SourceRecent ||
		g.open.Load() <= before[3] || g.size.Load() < before[5]+2 {
		t.Errorf("pending-restore physical read skipped geometry: calls=%v before=%v capture=%+v", g.calls(), before, result.Capture)
	}
}

func TestLegacyHistoryMetricPolicyCycleRejectsWithoutGeometry(t *testing.T) {
	s, g, _ := countingGeometryServer(t, false)
	request := captureRequest(s, false)
	before := g.calls()
	result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
		agent, _ := s.state.Agent("pane-1")
		agent.ScrollMaxOffset = 10
		s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
		agent.ScrollMaxOffset = 0
		s.state.CommitInventory([]*coordinator.AgentState{agent}, s.state.RevisionCounter())
		return herdr.PaneRead{Content: []byte(capturePage("A", "B"))}, nil
	})
	assertNoHistoryGeometryCalls(t, g, before)
	if err != nil || result.Capture.Admitted {
		t.Errorf("legacy metric cycle admitted: capture=%+v error=%v", result.Capture, err)
	}
}

func TestPhysicalGeometrySelectionKeepsShapeAndIdentityEligibility(t *testing.T) {
	for _, shape := range []string{"text", "missing-terminal"} {
		t.Run(shape, func(t *testing.T) {
			s, g, _ := countingGeometryServer(t, true)
			request := captureRequest(s, true)
			if shape == "text" {
				request.Format = "text"
			} else {
				request.Agent.TerminalID = ""
			}
			before := g.calls()
			result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
				return herdr.PaneRead{Content: []byte(capturePage("A", "B"))}, nil
			})
			assertNoHistoryGeometryCalls(t, g, before)
			if err != nil || result.Capture.Admitted {
				t.Errorf("ineligible physical shape admitted: capture=%+v error=%v", result.Capture, err)
			}
		})
	}
}

func TestLegacyHistoryReadErrorStillDoesNoGeometry(t *testing.T) {
	s, g, _ := countingGeometryServer(t, false)
	before := g.calls()
	want := errors.New("content failed")
	_, err := s.executeHistoryRead(context.Background(), captureRequest(s, false), func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
		return herdr.PaneRead{}, want
	})
	assertNoHistoryGeometryCalls(t, g, before)
	if !errors.Is(err, want) {
		t.Errorf("legacy content error=%v, want %v", err, want)
	}
}

func TestLegacyHistoryPendingAndPreviewNeedNoGeometry(t *testing.T) {
	s, g, _ := countingGeometryServer(t, false)
	pendingDeparture(s, 10)
	before := g.calls()
	first := executeCapture(t, s, capturePage("A", "B", "C"), false)
	if !first.Capture.Admitted || s.historyPending["pane-1"] != nil {
		t.Error("legacy pending request did not acknowledge")
	}
	request := captureRequest(s, false)
	request.Generation--
	result, err := s.executeHistoryRead(context.Background(), request, func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
		return herdr.PaneRead{Content: []byte(capturePage("B", "C", "D"))}, nil
	})
	assertNoHistoryGeometryCalls(t, g, before)
	if err != nil || result.Capture.Admitted || !result.Composed || result.Response["history_retry"] != true ||
		result.Response["content"] != capturePage("A", "B", "C", "D") || s.historyM.Content("pane-1", 0) != capturePage("A", "B", "C") {
		t.Errorf("geometry-independent preview=%+v error=%v", result, err)
	}
	if first.Capture.Snapshot.GeometryEpoch != 0 || first.Capture.Snapshot.Columns != 0 || first.Capture.Snapshot.Rows != 0 || first.Capture.Snapshot.ReadSource != history.SourceLegacy {
		t.Errorf("legacy capture gained geometry: %+v", first.Capture.Snapshot)
	}
}
