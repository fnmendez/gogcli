package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/api/docs/v1"

	"github.com/openclaw/gogcli/internal/docsedit"
	"github.com/openclaw/gogcli/internal/outfmt"
	"github.com/openclaw/gogcli/internal/ui"
)

type docsExactRangeCommentResult struct {
	DocumentID         string             `json:"documentId"`
	CommentID          string             `json:"commentId,omitempty"`
	Content            string             `json:"content"`
	Match              docsedit.TextRange `json:"match"`
	TabID              string             `json:"tabId,omitempty"`
	Assignee           string             `json:"assignee,omitempty"`
	RequiredRevisionID string             `json:"requiredRevisionId"`
	CommentUpdateState string             `json:"commentUpdateState"`
	ExactRange         bool               `json:"exactRange"`
}

func (c *DocsCommentsAddCmd) runExactRange(
	ctx context.Context,
	flags *RootFlags,
	documentID string,
	content string,
) error {
	if c.Occurrence != nil && *c.Occurrence <= 0 {
		return usage("--occurrence must be > 0")
	}
	if len([]byte(content)) > 2048 {
		return usage("comment content exceeds the Docs API limit of 2048 UTF-8 code units")
	}
	assignee := strings.TrimSpace(c.Assignee)
	if len([]byte(assignee)) > 2048 {
		return usage("--assignee exceeds the Docs API limit of 2048 UTF-8 code units")
	}
	c.Tab = strings.TrimSpace(c.Tab)

	client, docsSvc, err := requireDocsPreviewService(ctx, flags)
	if err != nil {
		return err
	}
	loaded, match, err := loadDocsExactRange(ctx, docsSvc, documentID, c.Tab, c.Find, c.Occurrence)
	if err != nil {
		return err
	}

	if dryRunErr := dryRunExit(ctx, flags, "docs.comments.add", map[string]any{
		"document_id":          documentID,
		"content":              content,
		"find":                 c.Find,
		"match":                match,
		"tab_id":               loaded.tabID,
		"assignee":             assignee,
		"required_revision_id": loaded.full.RevisionId,
		"exact_range":          true,
	}); dryRunErr != nil {
		return dryRunErr
	}

	rangeValue := map[string]any{
		"startIndex": match.StartIndex,
		"endIndex":   match.EndIndex,
	}
	if loaded.tabID != "" {
		rangeValue["tabId"] = loaded.tabID
	}
	insertComment := map[string]any{
		"content": content,
		"range":   rangeValue,
	}
	if assignee != "" {
		insertComment["assigneeEmailAddress"] = assignee
	}
	rawRequest, err := marshalDocsPreviewRequest(map[string]any{"insertComment": insertComment})
	if err != nil {
		return err
	}
	writeRevisionID, err := requireDocsPreviewEnabled(ctx, client, docsSvc, documentID, loaded.full.RevisionId)
	if err != nil {
		return err
	}
	response, err := executeDocsPreviewBatchUpdate(ctx, client, docsSvc, documentID, docsPreviewBatchUpdateRequest{
		Requests: []json.RawMessage{rawRequest},
		WriteControl: docsPreviewWriteControl{
			RequiredRevisionID: writeRevisionID,
		},
	})
	if err != nil {
		return err
	}
	if response.CommentUpdateState != docsCommentsAllSaved {
		return fmt.Errorf(
			"docs API returned commentUpdateState=%q; the comment may have partially committed and must be inspected before retrying",
			response.CommentUpdateState,
		)
	}

	return writeDocsExactRangeCommentResult(ctx, docsExactRangeCommentResult{
		DocumentID:         documentID,
		CommentID:          docsPreviewReplyString(response.Replies, "commentId"),
		Content:            content,
		Match:              match,
		TabID:              loaded.tabID,
		Assignee:           assignee,
		RequiredRevisionID: writeRevisionID,
		CommentUpdateState: response.CommentUpdateState,
		ExactRange:         true,
	})
}

func loadDocsExactRange(
	ctx context.Context,
	svc *docs.Service,
	documentID string,
	tabQuery string,
	find string,
	occurrence *int,
) (*docsLoadedTarget, docsedit.TextRange, error) {
	loaded, err := loadDocsSuggestionView(ctx, svc, documentID, tabQuery, docsSuggestionsInline)
	if err != nil {
		return nil, docsedit.TextRange{}, err
	}
	if strings.TrimSpace(loaded.full.RevisionId) == "" {
		return nil, docsedit.TextRange{}, errors.New("document response did not include a revision ID; refusing an unpinned comment write")
	}
	matches := docsedit.FindTextRanges(loaded.target, find, docsedit.SearchOptions{
		MatchCase:          true,
		RequireTextSegment: true,
		TabID:              loaded.tabID,
	})
	match, err := selectDocsExactMatch(matches, occurrence)
	if err != nil {
		return nil, docsedit.TextRange{}, err
	}
	if intersecting := docsSuggestionsIntersectingRange(enumerateDocsSuggestions(loaded.target), match); len(intersecting) > 0 {
		return nil, docsedit.TextRange{}, fmt.Errorf(
			"target range intersects existing suggestion %s; resolve it or choose another occurrence",
			intersecting[0].SuggestionID,
		)
	}
	return loaded, match, nil
}

func writeDocsExactRangeCommentResult(ctx context.Context, result docsExactRangeCommentResult) error {
	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), result)
	}
	u := ui.FromContext(ctx)
	u.Out().Linef("documentId\t%s", result.DocumentID)
	if result.CommentID != "" {
		u.Out().Linef("commentId\t%s", result.CommentID)
	}
	u.Out().Linef("range\t%d:%d", result.Match.StartIndex, result.Match.EndIndex)
	if result.TabID != "" {
		u.Out().Linef("tabId\t%s", result.TabID)
	}
	u.Out().Linef("commentUpdateState\t%s", result.CommentUpdateState)
	return nil
}
