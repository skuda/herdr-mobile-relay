package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/coordinator"
	"github.com/0cv/herdr-mobile-relay/internal/herdr"
	"github.com/0cv/herdr-mobile-relay/internal/history"
	"github.com/0cv/herdr-mobile-relay/internal/panesize"
	"github.com/0cv/herdr-mobile-relay/internal/question"
)

type historyIdentity struct {
	terminalID string
	generation int64
}

// historyReadToken belongs to an underlying read, not its single-flight followers.
type historyReadToken struct {
	paneID          string
	identity        historyIdentity
	sequence        uint64
	leaseRevision   uint64
	geometry        panesize.HistoryGeometry
	pendingSequence uint64
}

// historyPaneSizer is the history geometry API of the TUI lease manager.
type historyPaneSizer interface {
	LeaseHistoryState(paneID, terminalID string) (bool, uint64)
	BeginHistoryRead(ctx context.Context, paneID, terminalID string) (*panesize.HistoryRead, error)
	HistoryReadFence(paneID, terminalID string) panesize.HistoryFence
	HistoryReadUnsafe(paneID, terminalID string) bool
	HistoryTerminalReplaced(paneID, terminalID string) bool
	ForgetHistoryPane(paneID, terminalID string)
}

// historySizer is nil on backends whose lease manager has no history geometry.
func (s *Server) historySizer() historyPaneSizer {
	sizer, _ := s.paneSizeM.(historyPaneSizer)
	return sizer
}

func (s *Server) physicalHistorySource(agent *coordinator.AgentState) (bool, uint64) {
	sizer := s.historySizer()
	if agent == nil || sizer == nil || !s.paneSizeM.Available() {
		return false, 0
	}
	leased, revision := sizer.LeaseHistoryState(agent.PaneID, agent.TerminalID)
	return leased && agent.UsesNoScrollbackHistory(), revision
}

func (s *Server) readPaneResponse(ctx context.Context, request coordinator.PaneReadRequest) map[string]any {
	paneID := request.PaneID
	agent, _ := s.state.Agent(paneID)
	physical, leaseRevision := s.physicalHistorySource(agent)
	response, _ := s.dispatcher.HandleReadPaneWithOptions(ctx, request, coordinator.PaneReadOptions{
		Physical: physical, SourceRevision: leaseRevision,
		Execute: s.executeHistoryRead,
		ResizedRecently: func() bool {
			return s.paneSizeM != nil && s.paneSizeM.ResizedWithin(paneID, paneResizeSettleWindow)
		},
	})
	s.prepareAcceptedPaneInteraction(paneID, response)
	return response
}

func (s *Server) prepareAcceptedPaneInteraction(paneID string, response map[string]any) {
	if response["error"] != nil {
		return
	}
	interaction, _ := response["interaction"].(*question.Interaction)
	if interaction == nil {
		return
	}
	interaction = clonePaneInteraction(interaction)
	response["interaction"] = interaction
	if text := strings.TrimSpace(interaction.Other.Text); text != "" {
		s.state.RecordCustomAnswer(paneID, interaction.Question, text)
	}
	question.FillCustomAnswers(interaction, s.state.CustomAnswers(paneID))
}

func clonePaneInteraction(interaction *question.Interaction) *question.Interaction {
	if interaction == nil {
		return nil
	}
	clone := *interaction
	clone.Options = slices.Clone(interaction.Options)
	for i := range clone.Options {
		clone.Options[i].Summary = slices.Clone(interaction.Options[i].Summary)
	}
	return &clone
}

func historyContentContext(ctx context.Context, background bool) (context.Context, context.CancelFunc) {
	if background {
		return context.WithTimeout(ctx, 3*time.Second)
	}
	return ctx, func() {}
}

func (s *Server) executeHistoryRead(ctx context.Context, request coordinator.PaneCaptureRequest,
	readContent func(context.Context, coordinator.PaneCaptureRequest) (herdr.PaneRead, error),
) (coordinator.PaneReadResult, error) {
	scrollMetricsRevision := s.state.ScrollMetricsRevision(request.PaneID)
	agent := request.Agent
	sizer := s.historySizer()
	if agent == nil || !isClaudeLike(agent.Agent) {
		contentCtx, cancel := historyContentContext(ctx, request.Background)
		defer cancel()
		read, err := readContent(contentCtx, request)
		if err != nil {
			return coordinator.PaneReadResult{}, err
		}
		response, _ := s.classifyRawPane(request.PaneID, string(read.Content), request.Format)
		return coordinator.PaneReadResult{Read: read, Response: response}, nil
	}
	token := historyReadToken{paneID: request.PaneID}
	token.identity = historyIdentity{terminalID: agent.TerminalID, generation: request.Generation}
	s.historyPendingMu.Lock()
	if s.historyPendingClosed {
		s.historyPendingMu.Unlock()
		return coordinator.PaneReadResult{}, context.Canceled
	}
	s.historySequence++
	token.sequence = s.historySequence
	s.historyPendingMu.Unlock()
	physicalAtStart, leaseRevision := s.physicalHistorySource(agent)
	token.leaseRevision = leaseRevision
	var handle *panesize.HistoryRead
	var geometryErr error
	captureShape := request.Format == "ansi" && (request.Physical || !request.Resized)
	if request.Physical && captureShape && sizer != nil && s.paneSizeM.Available() && agent.TerminalID != "" {
		handle, geometryErr = sizer.BeginHistoryRead(ctx, request.PaneID, agent.TerminalID)
		if handle != nil {
			defer handle.Close()
		}
	}
	var geometryFence panesize.HistoryFence
	retainedUnsafe := false
	if !request.Physical && sizer != nil {
		geometryFence = sizer.HistoryReadFence(request.PaneID, token.identity.terminalID)
		retainedUnsafe = sizer.HistoryReadUnsafe(request.PaneID, token.identity.terminalID)
	}
	if captureShape {
		s.historyPendingMu.Lock()
		var expired bool
		token.pendingSequence, expired = s.pendingReadStartedLocked(request.PaneID, token.identity)
		s.historyPendingMu.Unlock()
		if expired {
			s.logger.Warn("trailing pane capture expired", "pane_id", request.PaneID)
		}
	}
	contentCtx, cancel := historyContentContext(ctx, request.Background)
	defer cancel()
	read, err := readContent(contentCtx, request)
	if err != nil {
		return coordinator.PaneReadResult{}, err
	}
	if handle != nil {
		token.geometry, geometryErr = handle.Finish()
	}
	current, exists := s.state.Agent(request.PaneID)
	terminalCurrent := exists && current.TerminalID == token.identity.terminalID
	if handle == nil && (errors.Is(geometryErr, panesize.ErrTerminalGone) || errors.Is(geometryErr, panesize.ErrHistoryReadUnsafe)) {
		terminalCurrent = false
	}
	if handle == nil && errors.Is(geometryErr, panesize.ErrHistoryPinPending) && sizer != nil &&
		sizer.HistoryTerminalReplaced(request.PaneID, token.identity.terminalID) {
		terminalCurrent = false
	}
	identityCurrent := terminalCurrent && s.state.Generation(request.PaneID) == token.identity.generation
	physicalNow, revisionNow := s.physicalHistorySource(current)
	if handle != nil {
		physicalNow, revisionNow = token.geometry.Leased && current != nil && current.UsesNoScrollbackHistory(), token.geometry.LeaseRevision
	}
	stablePolicy := physicalNow == physicalAtStart && revisionNow == token.leaseRevision && request.Physical == physicalAtStart &&
		s.state.ScrollMetricsRevision(request.PaneID) == scrollMetricsRevision && current != nil && agent.UsesNoScrollbackHistory() == current.UsesNoScrollbackHistory()
	raw := string(read.Content)
	response := map[string]any{"content": raw, "format": request.Format}
	liveDialog := false
	if !request.Background {
		response, liveDialog = s.classifyRawPane(request.PaneID, raw, request.Format)
	}
	layoutHint := liveDialog || historyDialog(raw, agent.Agent, agent.ProbeEnabled || agent.StrictAttention)
	attentionOpen := current != nil && (current.ProbePending || current.ScreenAttention == coordinator.ScreenWaiting)
	result := coordinator.PaneReadResult{Read: read, Response: response,
		Capture: coordinator.PaneReadCapture{Sequence: token.sequence, TerminalID: token.identity.terminalID, Generation: token.identity.generation}}
	if (handle != nil && geometryErr != nil) || errors.Is(geometryErr, panesize.ErrHistoryPinPending) {
		response["resize_settling"] = true
	}
	interaction, _ := response["interaction"].(*question.Interaction)
	eligible := request.Format == "ansi" &&
		len(read.Content) > 0 && interaction == nil && !layoutHint && !attentionOpen &&
		identityCurrent && stablePolicy && ctx.Err() == nil && s.state.ContentRevision(request.PaneID) == request.ContentRevision
	if request.Physical {
		eligible = eligible && handle != nil && geometryErr == nil && token.geometry.Known && token.geometry.Leased
	} else {
		if sizer != nil {
			retainedUnsafe = retainedUnsafe || sizer.HistoryReadUnsafe(request.PaneID, token.identity.terminalID)
			retainedUnsafe = retainedUnsafe || geometryFence != sizer.HistoryReadFence(request.PaneID, token.identity.terminalID)
		}
		eligible = eligible && !request.Resized && !retainedUnsafe
	}
	snapshotContext := history.SnapshotContext{TerminalID: token.identity.terminalID, ReadSource: history.SourceLegacy,
		GeometryEpoch: token.geometry.Epoch, LeaseRevision: token.leaseRevision,
		Columns: token.geometry.Columns, Rows: token.geometry.Rows, ClaudePromptGrammar: strings.Contains(strings.ToLower(agent.Agent), "claude")}
	if request.Physical {
		snapshotContext.ReadSource = history.SourceRecent
	}
	preview := func() {
		if !captureShape || interaction != nil || liveDialog || attentionOpen || !terminalCurrent || len(read.Content) == 0 {
			return
		}
		active, ok := s.historyActive[request.PaneID]
		if !ok || active.terminalID != token.identity.terminalID {
			return
		}
		if content, composed := s.historyM.PreviewSnapshot(request.PaneID, raw, snapshotContext); composed {
			response["content"] = content
			result.Composed = true
		}
		if !layoutHint && !(request.Physical && geometryErr != nil) {
			response["history_retry"] = true
		}
	}
	if !eligible {
		s.historyCaptureMu.Lock()
		preview()
		s.historyCaptureMu.Unlock()
		return result, nil
	}
	result.Capture.Snapshot = snapshotContext
	result.Capture.PendingSequence = token.pendingSequence
	if s.historyReadFinishedObserver != nil {
		s.historyReadFinishedObserver(token)
	}
	s.historyCaptureMu.Lock()
	var diagnostic *history.SnapshotAdmission
	defer func() {
		s.historyCaptureMu.Unlock()
		if diagnostic != nil {
			s.logHistoryAdmission(token, *diagnostic)
		}
	}()
	active, ok := s.historyActive[request.PaneID]
	if !ok || active != token.identity || token.sequence <= s.historyArchived[request.PaneID] || ctx.Err() != nil || s.historyClosed {
		preview()
		return result, nil
	}
	content, _, admission := s.historyM.AdmitSnapshot(request.PaneID, raw, snapshotContext, 0)
	if s.historyAdmissionObserver != nil {
		s.historyAdmissionObserver(token, admission)
	}
	if admission.Admitted {
		s.recordHistoryAdmissionLocked(token, admission)
		diagnostic = &admission
		response["content"] = content
		result.Capture.Admitted = true
		s.historyArchived[request.PaneID] = token.sequence
		s.historyPendingMu.Lock()
		s.acknowledgeHistoryLocked(token)
		s.historyPendingMu.Unlock()
	}
	return result, nil
}

// classifyRawPane also reports a live question dialog found for a probe-governed
// or strict-attention agent.
func (s *Server) classifyRawPane(paneID, content, format string) (map[string]any, bool) {
	agent, _ := s.state.Agent(paneID)
	agentName := ""
	if agent != nil {
		agentName = agent.Agent
	}
	classification := question.Classify(content, agentName)
	liveDialog := false
	if agent != nil && (agent.ProbeGoverned() || agent.StrictAttention) {
		live, _ := question.ClassifyLive(content, agentName)
		identity := coordinator.LiveIdentity(live)
		liveDialog = identity != ""
		if agent.StrictAttention && !agent.ProbePending && liveDialog && identity == agent.LiveIdentity && live.Kind == agent.AttentionKind {
			classification = classificationFromAgent(agent)
		} else if liveDialog || classification.Kind == question.AttentionQuestion || classification.Kind == question.AttentionApproval {
			classification = unknownPaneClassification()
		}
	}
	response := map[string]any{"content": content, "attention_kind": classification.Kind,
		"prompt": classification.Prompt, "command": classification.Command, "options": classification.Options,
		"interaction": classification.Interaction, "format": format}
	return response, liveDialog
}

func (s *Server) captureTerminalHistory(ctx context.Context, paneID string) (string, error) {
	agent, _ := s.state.Agent(paneID)
	physical, _ := s.physicalHistorySource(agent)
	lines := history.MaxLines
	if physical {
		lines = history.PhysicalCaptureLines
	}
	request := coordinator.PaneCaptureRequest{PaneID: paneID, Agent: agent, Generation: s.state.Generation(paneID),
		ContentRevision: s.state.ContentRevision(paneID), Format: "ansi", Lines: lines, Physical: physical, Background: true}
	result, err := s.executeHistoryRead(ctx, request, func(ctx context.Context, request coordinator.PaneCaptureRequest) (herdr.PaneRead, error) {
		if request.Physical {
			return s.herdrC.ReadPaneRecent(ctx, paneID, request.Lines, "ansi")
		}
		return s.herdrC.ReadPane(ctx, paneID, request.Lines, "ansi")
	})
	if content, ok := result.Response["content"].(string); ok {
		return content, err
	}
	return string(result.Read.Content), err
}

type historyMinuteCounters struct {
	started                                                                                 time.Time
	admissions, initial, boundary, stationary, replaced, forward, held, reverse, freezes    int
	heldMajority, pairBudget                                                                int
	matchedRows, retiredRows, replacedRows, heldAddedRows, heldEvictedRows, heldExpiredRows int
	retractionEvents, retractedRows, dpPairs, maxDPPairs, currentHeldRows                   int
	boundaryReconciledRows, boundaryRefused, boundarySeamKept                               int
}

func (s *Server) recordHistoryAdmissionLocked(token historyReadToken, d history.SnapshotAdmission) {
	if d.Class == "legacy" && d.BoundaryReconciledRows == 0 && d.BoundaryRefused == 0 && d.BoundarySeamKept == 0 &&
		d.HeldExpiredRows == 0 && d.HeldEvictedRows == 0 && s.historyCounters[token.paneID] == nil {
		return
	}
	if s.historyCounters == nil {
		s.historyCounters = make(map[string]*historyMinuteCounters)
	}
	counter := s.historyCounters[token.paneID]
	if counter == nil {
		counter = &historyMinuteCounters{started: s.historyNow()}
		s.historyCounters[token.paneID] = counter
	}
	counter.boundaryReconciledRows += d.BoundaryReconciledRows
	counter.boundaryRefused += d.BoundaryRefused
	counter.boundarySeamKept += d.BoundarySeamKept
	if d.Class == "legacy" {
		counter.heldExpiredRows += d.HeldExpiredRows
		counter.heldEvictedRows += d.HeldEvictedRows
		counter.currentHeldRows = d.HeldTotalRows
		return
	}
	counter.admissions++
	switch d.Class {
	case "initial":
		counter.initial++
	case "boundary":
		counter.boundary++
	case "stationary":
		counter.stationary++
	case "replaced":
		counter.replaced++
	case "forward":
		counter.forward++
	case "held":
		counter.held++
	case "reverse":
		counter.reverse++
	case "freeze":
		counter.freezes++
		if d.Reason == "held_majority" {
			counter.heldMajority++
		}
		if d.Reason == "pair_budget" {
			counter.pairBudget++
		}
	}
	counter.matchedRows += d.MatchedRows
	counter.retiredRows += d.RetiredRows
	counter.replacedRows += d.ReplacedRows
	counter.heldAddedRows += d.HeldAddedRows
	counter.heldEvictedRows += d.HeldEvictedRows
	counter.heldExpiredRows += d.HeldExpiredRows
	counter.retractionEvents += d.RetractionCount
	counter.retractedRows += d.RetractedRows
	counter.dpPairs += d.DPPairs
	counter.maxDPPairs = max(counter.maxDPPairs, d.DPPairs)
	counter.currentHeldRows = d.HeldTotalRows
}

func (s *Server) logHistoryAdmission(token historyReadToken, d history.SnapshotAdmission) {
	if d.Class == "freeze" {
		share := 0.0
		if d.OldNonblank > 0 {
			share = float64(d.HeldNonblank) / float64(d.OldNonblank)
		}
		s.logger.Warn("physical history discontinuity", "pane_id", token.paneID, "sequence", token.sequence, "source", history.SourceRecent,
			"pty_epoch", token.geometry.Epoch, "lease_revision", token.leaseRevision, "reason", d.Reason,
			"held_nonblank", d.HeldNonblank, "old_nonblank", d.OldNonblank, "matched_nonblank", d.MatchedNonblank,
			"replaced_nonblank", d.ReplacedNonblank, "retired_nonblank", d.RetiredNonblank,
			"matched_rows", d.MatchedRows, "replaced_rows", d.ReplacedRows, "retired_rows", d.RetiredRows, "held_share", share, "dp_pairs", d.DPPairs)
	}
	if d.HeldEvictedRows > 0 {
		s.logger.Warn("physical history held rows removed", "pane_id", token.paneID, "reason", "held_capacity", "held_evicted_rows", d.HeldEvictedRows)
	}
	if d.HeldExpiredRows > 0 {
		s.logger.Warn("physical history held rows removed", "pane_id", token.paneID, "reason", "archive_pin_expiry", "held_expired_rows", d.HeldExpiredRows)
	}
}

func (s *Server) flushHistoryCounters(now time.Time) {
	type report struct {
		paneID   string
		counters historyMinuteCounters
	}
	var reports []report
	s.historyCaptureMu.Lock()
	for paneID, counter := range s.historyCounters {
		if now.Sub(counter.started) < time.Minute {
			continue
		}
		reports = append(reports, report{paneID, *counter})
		s.historyCounters[paneID] = &historyMinuteCounters{started: now, currentHeldRows: counter.currentHeldRows}
	}
	s.historyCaptureMu.Unlock()
	for _, report := range reports {
		c := report.counters
		s.logger.Info("physical history minute", "pane_id", report.paneID, "admissions", c.admissions,
			"initial", c.initial, "boundary", c.boundary, "stationary", c.stationary, "replaced", c.replaced, "forward", c.forward, "held", c.held, "reverse", c.reverse,
			"freezes", c.freezes, "held_majority", c.heldMajority, "pair_budget", c.pairBudget,
			"matched_rows", c.matchedRows, "retired_rows", c.retiredRows, "replaced_rows", c.replacedRows,
			"held_added_rows", c.heldAddedRows, "held_evicted_rows", c.heldEvictedRows, "held_expired_rows", c.heldExpiredRows, "held_total_rows", c.currentHeldRows,
			"retraction_events", c.retractionEvents, "retracted_rows", c.retractedRows, "dp_pairs", c.dpPairs, "max_dp_pairs", c.maxDPPairs,
			"boundary_reconciled_rows", c.boundaryReconciledRows, "boundary_refused", c.boundaryRefused, "boundary_seam_kept", c.boundarySeamKept)
	}
}
