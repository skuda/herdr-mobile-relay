package app

import (
	"context"
	"strings"
	"time"

	"github.com/0cv/herdr-mobile-relay/internal/agentkind"
	"github.com/0cv/herdr-mobile-relay/internal/agentroots"
	"github.com/0cv/herdr-mobile-relay/internal/conversation"
	"github.com/0cv/herdr-mobile-relay/internal/coordinator"
	"github.com/0cv/herdr-mobile-relay/internal/history"
	"github.com/0cv/herdr-mobile-relay/internal/protocol"
	"github.com/0cv/herdr-mobile-relay/internal/question"
	"github.com/0cv/herdr-mobile-relay/internal/transport"
)

func (s *Server) captureHistoryLoop(ctx context.Context) {
	ticker := time.NewTicker(history.CaptureInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.captureHistoryTick(now)
			s.flushHistoryCounters(now)
		}
	}
}

func historyCaptureEligible(agent *coordinator.AgentState) bool {
	return agent != nil && isClaudeLike(agent.Agent) && (agent.RawStatus == "working" || agent.RawStatus == "blocked")
}

func (s *Server) scheduleHistoryCapture(ctx context.Context, paneID string) {
	if s.historyTasks == nil {
		return
	}
	s.historyCaptureMu.Lock()
	scheduledAt := s.historyNow()
	minimumInterval := history.CaptureInterval - history.CaptureInterval/4
	if s.historyClosed || s.historyInflight[paneID] || scheduledAt.Sub(s.historyLast[paneID]) < minimumInterval {
		s.historyCaptureMu.Unlock()
		return
	}
	s.historyInflight[paneID] = true
	s.historyCaptureMu.Unlock()

	started := s.historyTasks.Start(func(taskCtx context.Context) {
		defer func() {
			s.historyCaptureMu.Lock()
			delete(s.historyInflight, paneID)
			s.historyCaptureMu.Unlock()
		}()
		if s.historyCaptureDeferred(paneID) {
			return
		}
		s.historyCaptureMu.Lock()
		s.historyLast[paneID] = scheduledAt
		s.historyCaptureMu.Unlock()
		s.syncHistoryPanes()
		_, _ = s.captureTerminalHistory(taskCtx, paneID)
	})
	if started {
		return
	}
	s.historyCaptureMu.Lock()
	delete(s.historyInflight, paneID)
	s.historyCaptureMu.Unlock()
}

func (s *Server) syncHistoryPanes() {
	s.syncHistorySnapshot(s.state.InventorySnapshot())
}

func (s *Server) syncHistorySnapshot(snapshot coordinator.InventorySnapshot) {
	if !snapshot.Established {
		return
	}
	agents := snapshot.Agents
	active := make(map[string]historyIdentity, len(agents))
	otherTerminals := make(map[string]string)
	for _, agent := range agents {
		if isClaudeLike(agent.Agent) {
			active[agent.PaneID] = historyIdentity{terminalID: agent.TerminalID, generation: agent.Generation}
		} else {
			otherTerminals[agent.PaneID] = agent.TerminalID
		}
	}
	forgotten := make(map[string]string)
	s.historyCaptureMu.Lock()
	if snapshot.Revision < s.historyInventoryRevision {
		s.historyCaptureMu.Unlock()
		return
	}
	s.historyInventoryRevision = snapshot.Revision
	if !s.historyReconciled {
		present := make(map[string]bool, len(active))
		for paneID := range active {
			present[paneID] = true
		}
		s.historyM.Reconcile(present)
		s.historyReconciled = true
	}
	for paneID, previous := range s.historyOtherTerminals {
		current, exists := otherTerminals[paneID]
		if identity, claudeLike := active[paneID]; claudeLike {
			current, exists = identity.terminalID, true
		}
		if !exists || current != previous {
			forgotten[paneID] = previous
		}
	}
	s.historyOtherTerminals = otherTerminals
	for paneID, previous := range s.historyActive {
		current, exists := active[paneID]
		if exists && (previous.terminalID == "" || current.terminalID == "" || previous.terminalID == current.terminalID) {
			continue
		}
		delete(s.historyActive, paneID)
		delete(s.historyLast, paneID)
		delete(s.historyArchived, paneID)
		delete(s.historyCounters, paneID)
		s.historyM.Discard(paneID)
		forgotten[paneID] = previous.terminalID
	}
	for paneID, identity := range active {
		s.historyActive[paneID] = identity
	}
	s.historyPendingMu.Lock()
	s.historyPendingActive = active
	for paneID, revision := range s.historyStatusRevision {
		if _, exists := active[paneID]; !exists && revision <= snapshot.Revision {
			delete(s.historyStatusRevision, paneID)
		}
	}
	for paneID, pending := range s.historyPending {
		if pending.revision > snapshot.Revision {
			continue
		}
		identity, exists := active[paneID]
		if !exists || identity.terminalID != pending.identity.terminalID {
			delete(s.historyPending, paneID)
		} else {
			pending.identity = identity
		}
	}
	s.historyPendingMu.Unlock()
	s.historyCaptureMu.Unlock()
	if sizer := s.historySizer(); sizer != nil {
		for paneID, terminalID := range forgotten {
			sizer.ForgetHistoryPane(paneID, terminalID)
		}
	}
}

func (s *Server) handleConversationHistory(client *transport.ClientConn, inbound protocol.Inbound) {
	action := "get_conversation_history"
	reply := s.reply(client, inbound.RequestID, action, inbound.PaneID)
	agent, exists := s.state.Agent(inbound.PaneID)
	if !exists {
		reply.fail("Agent is unavailable")
		return
	}
	generation := s.state.Generation(inbound.PaneID)
	browser := s.conversationB
	if browser == nil || browser.Reader() != s.conversationM {
		s.logger.Warn("conversation browser is unavailable", "pane_id", inbound.PaneID)
		reply.fail("Conversation history could not be read")
		return
	}
	if !s.kimiSelectionCurrent(client.Context(), agent) {
		reply.fail("Kimi session changed")
		return
	}
	var page conversation.BrowsePage
	var historyErr error
	if inbound.Observe && supportsConversationActivity(agent.Agent) {
		page, historyErr = s.conversationFeedPage(client, inbound, agent)
	} else {
		page, historyErr = browser.ReadPage(client.Context(), conversation.BrowseRequest{
			Scope: conversationScope(agent), Cursor: inbound.Cursor, Limit: inbound.Limit, Retry: inbound.Retry,
		})
	}
	if historyErr != nil {
		s.logger.Warn("conversation history read failed", "pane_id", inbound.PaneID)
		reply.fail("Conversation history could not be read")
		return
	}
	page = page.WithEditDiffs(agent.Agent)
	if s.conversationHistoryReadObserver != nil {
		s.conversationHistoryReadObserver()
	}
	current, currentExists := s.state.Agent(inbound.PaneID)
	if !currentExists || s.state.Generation(inbound.PaneID) != generation ||
		!sameConversationTuple(agent, current) || !s.kimiSelectionCurrent(client.Context(), agent) ||
		s.authorizeDeviceAction(client, protocol.ActionMetadata{Operation: action, Class: protocol.ActionReadOnly}, "") != nil {
		reply.fail("Agent changed while conversation history was loading")
		return
	}
	reply.complete(page)
}

func (s *Server) latestConversationResponse(agent, sessionID string, project conversation.ProjectContext) string {
	if s.conversationM == nil || conversation.IsKimi(agent) || strings.TrimSpace(sessionID) == "" || !conversation.Supported(agent) {
		return ""
	}
	entries, err := s.conversationM.ReadLatest(agent, project, sessionID, 1)
	if err != nil || len(entries) == 0 {
		return ""
	}
	entry := entries[len(entries)-1]
	if entry.Role != "assistant" || strings.TrimSpace(entry.Text) == "" {
		return ""
	}
	return entry.Text
}

func historyDialog(content, agent string, strict bool) bool {
	if question.LayoutHint(content) {
		return true
	}
	if !strict {
		return false
	}
	classification, _ := question.ClassifyLive(content, agent)
	return coordinator.LiveIdentity(classification) != ""
}

func (s *Server) captureFinishedPane(ctx context.Context, paneID, agent, cwd, sessionID string, project conversation.ProjectContext) string {
	if conversation.IsKimi(agent) {
		current, exists := s.state.Agent(paneID)
		if !exists || current.Agent != agent || current.SessionID != sessionID || current.Cwd != cwd || s.conversationM == nil {
			return ""
		}
		entries, err := s.readAgentConversation(ctx, current, 1)
		if err != nil {
			return ""
		}
		if len(entries) > 0 {
			entry := entries[len(entries)-1]
			if entry.Role == "assistant" && strings.TrimSpace(entry.Text) != "" {
				return entry.Text
			}
		}
	}
	if response := s.latestConversationResponse(agent, sessionID, project); response != "" {
		return response
	}
	s.syncHistoryPanes()
	completionContent, err := s.captureTerminalHistory(ctx, paneID)
	if err != nil || completionContent == "" {
		return ""
	}
	if response := question.LatestCompletedResponse(completionContent); response != "" {
		return response
	}
	return question.PaneSummary(completionContent)
}

func locatedAgentDir(home, agent string, location conversation.Location) string {
	return agentroots.AgentDirForSession(home, agent, location.Path)
}

func sameConversationTuple(left, right *coordinator.AgentState) bool {
	if left == nil || right == nil {
		return false
	}
	leftProject := projectContextForAgent(left)
	rightProject := projectContextForAgent(right)
	return left.Agent == right.Agent &&
		left.Cwd == right.Cwd &&
		leftProject == rightProject &&
		left.SessionID == right.SessionID &&
		left.ConversationProcess == right.ConversationProcess &&
		left.ConversationSource == right.ConversationSource &&
		left.ConversationReason == right.ConversationReason &&
		left.ConversationInferred == right.ConversationInferred
}

func isClaudeLike(agent string) bool {
	kind := agentkind.Of(agent)
	return kind == agentkind.Claude || kind == agentkind.Qoder
}
