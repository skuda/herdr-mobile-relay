package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/0cv/herdr-mobile-relay/internal/panesize"
	"github.com/0cv/herdr-mobile-relay/internal/protocol"
	"github.com/0cv/herdr-mobile-relay/internal/transport"
)

func (s *Server) handleReadPane(ctx context.Context, client *transport.ClientConn, inbound protocol.Inbound) {
	request := s.paneReadRequest(client, inbound)
	s.stopPaneWatch(client.ID(), inbound.PaneID)
	resp := s.readPaneResponse(ctx, request)
	resp["request_id"] = inbound.RequestID
	if inbound.Target != nil {
		resp["target"] = *inbound.Target
	}
	resp = fitPaneContentResponse(resp)
	if unchanged := unchangedPaneResponse(inbound.ContentFingerprint, resp); unchanged != nil {
		s.hub.Send(client, unchanged)
		return
	}
	s.hub.Send(client, resp)
}

// Resize Session is a per-device opt-in. A PTY resize Herdr does not perform
// leaves its grid at the layout size while the application draws at the
// leased one, so the desktop and SSH views of a leased pane look garbled
// (issue 60); Herdr exposes no absolute rows/columns operation to avoid that.
// Apps up to 0.22.7 leased automatically whenever the relay advertised
// pane_size_lease, so only a request carrying opt_in is honoured: anything
// else fails before any Herdr, process or TTY access. Release stays an
// idempotent cleanup; immediate skips the navigation grace.
func (s *Server) handlePaneSizeCommand(ctx context.Context, client *transport.ClientConn, inbound protocol.Inbound) {
	reply := s.reply(client, inbound.RequestID, inbound.Type, inbound.PaneID)
	if inbound.Type == "release_pane_size" {
		if err := s.paneSizeM.Release(ctx, client.ID(), inbound.PaneID, inbound.Immediate); err != nil {
			reply.fail(panesize.PublicMessage(err))
			return
		}
		reply.complete(nil)
		return
	}
	if !inbound.OptIn || !s.paneSizeM.Available() {
		reply.fail(panesize.ErrUnavailable.Error())
		return
	}
	columns, rows, err := s.paneSizeM.Acquire(ctx, client.ID(), inbound.PaneID, inbound.Columns, inbound.Rows)
	if err != nil {
		s.logger.Debug("pane size lease failed", "pane_id", inbound.PaneID, "error", err)
		reply.fail(panesize.PublicMessage(err))
		return
	}
	reply.complete(map[string]any{"columns": columns, "rows": rows})
}

func (s *Server) currentPaneRevision(ctx context.Context, paneID string) (int64, error) {
	inventory, err := s.herdrC.GetInventory(ctx)
	if err != nil {
		return 0, err
	}
	for _, pane := range inventory.Panes {
		if pane.ID == paneID {
			return int64(pane.Revision), nil
		}
	}
	return 0, fmt.Errorf("pane %q was not found", paneID)
}

func successfulPaneContent(response map[string]any) (string, bool) {
	if _, failed := response["error"]; failed {
		return "", false
	}
	content, ok := response["content"].(string)
	return content, ok
}

func paneFingerprint(content string) string {
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf("%x", sum[:8])
}

func paneFrameFingerprint(response map[string]any) string {
	state := []any{
		response["content"],
		response["format"],
		response["truncated"],
		response["viewport_only"],
		response["viewport_rows"],
		response["resize_settling"],
		response["attention_kind"],
		response["prompt"],
		response["command"],
		response["options"],
		response["interaction"],
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return paneFingerprint(fmt.Sprint(state...))
	}
	return paneFingerprint(string(encoded))
}

func unchangedPaneResponse(knownFingerprint string, response map[string]any) map[string]any {
	content, ok := successfulPaneContent(response)
	if !ok {
		return nil
	}
	fingerprint := paneFingerprint(content)
	response["content_fingerprint"] = fingerprint
	if knownFingerprint == "" || knownFingerprint != fingerprint {
		return nil
	}
	paneID, _ := response["pane_id"].(string)
	return map[string]any{
		"type":                "pane_unchanged",
		"request_id":          response["request_id"],
		"pane_id":             paneID,
		"content_fingerprint": fingerprint,
		"target":              response["target"],
	}
}
