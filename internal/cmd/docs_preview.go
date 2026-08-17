package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"google.golang.org/api/docs/v1"
	"google.golang.org/api/option"
)

const docsPreviewResponseLimit = 4 << 20

const docsPreviewProbePrefix = "__gogcli_preview_probe_"

type docsPreviewWriteControl struct {
	WriteMode          string `json:"writeMode,omitempty"`
	RequiredRevisionID string `json:"requiredRevisionId,omitempty"`
}

type docsPreviewBatchUpdateRequest struct {
	Requests     []json.RawMessage       `json:"requests"`
	WriteControl docsPreviewWriteControl `json:"writeControl"`
}

type docsPreviewSuggestionResponse struct {
	CreatedSuggestionIDs        []string `json:"createdSuggestionIds"`
	UpdatedSummarySuggestionIDs []string `json:"updatedSummarySuggestionIds"`
	DeletedSuggestionIDs        []string `json:"deletedSuggestionIds"`
	AcceptedSuggestionIDs       []string `json:"acceptedSuggestionIds"`
	RejectedSuggestionIDs       []string `json:"rejectedSuggestionIds"`
}

type docsPreviewBatchUpdateResponse struct {
	DocumentID          string                          `json:"documentId"`
	Replies             []map[string]json.RawMessage    `json:"replies"`
	WriteControl        docsPreviewWriteControl         `json:"writeControl"`
	SuggestionResponses []docsPreviewSuggestionResponse `json:"suggestionResponses"`
	CommentUpdateState  string                          `json:"commentUpdateState"`
}

type docsPreviewHTTPError struct {
	StatusCode int
	Status     string
	Body       string
}

func (e *docsPreviewHTTPError) Error() string {
	body := strings.TrimSpace(e.Body)
	if body == "" {
		return fmt.Sprintf("docs API preview request failed: %s", e.Status)
	}
	return fmt.Sprintf("docs API preview request failed: %s: %s", e.Status, body)
}

func marshalDocsPreviewRequest(value any) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode Docs API preview request: %w", err)
	}
	return data, nil
}

func marshalGeneratedDocsPreviewRequest(request *docs.Request) (json.RawMessage, error) {
	if request == nil {
		return nil, fmt.Errorf("encode Docs API preview request: nil request")
	}
	return marshalDocsPreviewRequest(request)
}

func executeDocsPreviewBatchUpdate(
	ctx context.Context,
	client *http.Client,
	docsSvc *docs.Service,
	documentID string,
	body docsPreviewBatchUpdateRequest,
) (*docsPreviewBatchUpdateResponse, error) {
	if client == nil {
		return nil, fmt.Errorf("docs API preview HTTP client is required")
	}
	if docsSvc == nil {
		return nil, fmt.Errorf("docs API service is required")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode Docs API preview batch update: %w", err)
	}

	endpoint := strings.TrimRight(docsSvc.BasePath, "/") +
		"/v1/documents/" + url.PathEscape(documentID) + ":batchUpdate"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("create Docs API preview request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if userAgent := strings.TrimSpace(docsSvc.UserAgent); userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send Docs API preview request (result unknown; do not retry blindly): %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, docsPreviewResponseLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read Docs API preview response (result unknown; do not retry blindly): %w", err)
	}
	if len(responseBody) > docsPreviewResponseLimit {
		return nil, fmt.Errorf("docs API preview response exceeded %d bytes", docsPreviewResponseLimit)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &docsPreviewHTTPError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Body:       string(responseBody),
		}
	}

	var result docsPreviewBatchUpdateResponse
	if err := json.Unmarshal(responseBody, &result); err != nil {
		return nil, fmt.Errorf("decode Docs API preview response (result unknown; do not retry blindly): %w", err)
	}
	return &result, nil
}

func requireDocsPreviewService(
	ctx context.Context,
	flags *RootFlags,
) (*http.Client, *docs.Service, error) {
	account, err := requireAccount(flags)
	if err != nil {
		return nil, nil, err
	}
	client, err := docsHTTPClient(ctx, account)
	if err != nil {
		return nil, nil, err
	}
	svc, err := docs.NewService(ctx, option.WithHTTPClient(client))
	if err != nil {
		return nil, nil, fmt.Errorf("create Docs API preview service: %w", err)
	}
	// Preview fields are absent from the generated client, so writes use the raw
	// HTTP client. Reads must use that exact client too: Docs revision IDs cannot
	// be shared across authenticated clients, even for the same delegated user.
	return client, svc, nil
}

func requireDocsPreviewEnabled(
	ctx context.Context,
	client *http.Client,
	docsSvc *docs.Service,
	documentID string,
	revisionID string,
) (string, error) {
	probeRequest, err := newDocsPreviewProbeRequest()
	if err != nil {
		return "", err
	}
	response, err := executeDocsPreviewBatchUpdate(ctx, client, docsSvc, documentID, docsPreviewBatchUpdateRequest{
		Requests: []json.RawMessage{probeRequest},
		WriteControl: docsPreviewWriteControl{
			WriteMode:          docsWriteModeSuggest,
			RequiredRevisionID: revisionID,
		},
	})
	if err != nil {
		return "", fmt.Errorf("docs API Developer Preview preflight failed; the target mutation was not sent: %w", err)
	}
	if response.CommentUpdateState != docsCommentsNoUpdates {
		return "", fmt.Errorf(
			"docs API Developer Preview is not active for this credential (preflight state %q); the target mutation was not sent",
			response.CommentUpdateState,
		)
	}
	if len(response.SuggestionResponses) != 1 {
		return "", fmt.Errorf(
			"docs API Developer Preview preflight returned %d suggestion responses; the target mutation was not sent",
			len(response.SuggestionResponses),
		)
	}
	latestRevisionID := strings.TrimSpace(response.WriteControl.RequiredRevisionID)
	if latestRevisionID == "" {
		return "", errors.New("docs API Developer Preview preflight returned no revision ID; the target mutation was not sent")
	}
	return latestRevisionID, nil
}

func newDocsPreviewProbeRequest() (json.RawMessage, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate Docs API Developer Preview preflight marker: %w", err)
	}
	marker := docsPreviewProbePrefix + hex.EncodeToString(nonce[:]) + "__"
	return marshalGeneratedDocsPreviewRequest(&docs.Request{
		ReplaceAllText: &docs.ReplaceAllTextRequest{
			ContainsText: &docs.SubstringMatchCriteria{Text: marker, MatchCase: true},
			ReplaceText:  marker + "x",
		},
	})
}

func (r *docsPreviewBatchUpdateResponse) affectedSuggestionIDs() []string {
	if r == nil {
		return nil
	}
	var ids []string
	for _, response := range r.SuggestionResponses {
		ids = append(ids, response.CreatedSuggestionIDs...)
		ids = append(ids, response.UpdatedSummarySuggestionIDs...)
	}
	return sortedUniqueStrings(ids)
}

func docsPreviewReplyString(replies []map[string]json.RawMessage, field string) string {
	for _, reply := range replies {
		for _, raw := range reply {
			var value any
			if json.Unmarshal(raw, &value) == nil {
				if result := findDocsPreviewStringField(value, field); result != "" {
					return result
				}
			}
		}
	}
	return ""
}

func findDocsPreviewStringField(value any, field string) string {
	switch typed := value.(type) {
	case map[string]any:
		if candidate, ok := typed[field].(string); ok && strings.TrimSpace(candidate) != "" {
			return candidate
		}
		for _, child := range typed {
			if candidate := findDocsPreviewStringField(child, field); candidate != "" {
				return candidate
			}
		}
	case []any:
		for _, child := range typed {
			if candidate := findDocsPreviewStringField(child, field); candidate != "" {
				return candidate
			}
		}
	}
	return ""
}
