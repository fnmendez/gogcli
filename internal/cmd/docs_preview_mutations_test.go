package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/openclaw/gogcli/internal/docsedit"
)

type docsPreviewMutationFixture struct {
	t              *testing.T
	before         string
	find           string
	replace        string
	revision       string
	mutated        bool
	partialState   string
	postStatus     int
	postCount      int
	preflightCount int
	lastPreflight  map[string]any
	previewEnabled bool
	lastBatch      map[string]any
	suggestionID   string
	commentReply   bool
	existingTarget bool
	tabID          string
	tabTitle       string
	revisionDrift  bool
	baselineGets   int
	server         *httptest.Server
}

func newDocsPreviewMutationFixture(t *testing.T, before, replacement string) *docsPreviewMutationFixture {
	t.Helper()
	fixture := &docsPreviewMutationFixture{
		t:              t,
		before:         before,
		find:           "Y",
		replace:        replacement,
		revision:       "rev-1",
		partialState:   docsCommentsAllSaved,
		suggestionID:   "suggest.1",
		previewEnabled: true,
	}
	fixture.server = httptest.NewServer(http.HandlerFunc(fixture.serveHTTP))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *docsPreviewMutationFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/v1/documents/doc1" {
		mode := r.URL.Query().Get("suggestionsViewMode")
		var body map[string]any
		switch {
		case !f.mutated:
			f.baselineGets++
			revision := f.revision
			if f.revisionDrift && f.baselineGets > 1 {
				revision = "rev-drift"
			}
			body = docsPreviewPlainDocument(f.before, revision)
			if mode == docsSuggestionsInline && f.existingTarget {
				body = docsPreviewSuggestedDocument(f.before, f.find, "", "existing.1", revision)
			}
		case mode == docsSuggestionsInline:
			body = docsPreviewSuggestedDocument(f.before, f.find, f.replace, f.suggestionID, "rev-2")
		case mode == docsSuggestionsRejected:
			body = docsPreviewPlainDocument(f.before, "rev-2")
		case mode == docsSuggestionsAccepted:
			body = docsPreviewPlainDocument(strings.Replace(f.before, f.find, f.replace, 1), "rev-2")
		default:
			body = docsPreviewPlainDocument(f.before, "rev-2")
		}
		if f.tabID != "" {
			body = docsPreviewTabDocument(body, f.tabID, f.tabTitle)
		}
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/documents/doc1:batchUpdate" {
		var batch map[string]any
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			f.t.Fatalf("decode batch update: %v", err)
		}
		f.lastBatch = batch
		requests, _ := f.lastBatch["requests"].([]any)
		if docsPreviewTestBatchIsProbe(requests) {
			f.preflightCount++
			f.lastPreflight = f.lastBatch
			response := map[string]any{
				"documentId": "doc1",
				"replies":    []any{map[string]any{"replaceAllText": map[string]any{}}},
				"writeControl": map[string]any{
					"requiredRevisionId": "rev-preflight",
				},
			}
			if f.previewEnabled {
				response["commentUpdateState"] = docsCommentsNoUpdates
				response["suggestionResponses"] = []any{map[string]any{}}
			}
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		f.postCount++
		if f.postStatus != 0 {
			w.WriteHeader(f.postStatus)
			_, _ = io.WriteString(w, `{"error":{"message":"preview denied"}}`)
			return
		}
		f.mutated = true
		if f.commentReply {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"documentId": "doc1",
				"replies": []any{map[string]any{
					"insertComment": map[string]any{"comment": map[string]any{"commentId": "comment.1"}},
				}},
				"commentUpdateState": f.partialState,
			})
			return
		}
		responses := []any{map[string]any{"createdSuggestionIds": []string{f.suggestionID}}}
		if f.replace != "" {
			responses = append(responses, map[string]any{"updatedSummarySuggestionIds": []string{f.suggestionID}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"documentId":          "doc1",
			"suggestionResponses": responses,
			"commentUpdateState":  f.partialState,
		})
		return
	}
	http.NotFound(w, r)
}

func docsPreviewTestBatchIsProbe(requests []any) bool {
	if len(requests) != 1 {
		return false
	}
	request, ok := requests[0].(map[string]any)
	if !ok {
		return false
	}
	replaceAll, ok := request["replaceAllText"].(map[string]any)
	if !ok {
		return false
	}
	contains, ok := replaceAll["containsText"].(map[string]any)
	if !ok {
		return false
	}
	text, _ := contains["text"].(string)
	return strings.HasPrefix(text, docsPreviewProbePrefix)
}

func docsPreviewTabDocument(document map[string]any, tabID, title string) map[string]any {
	return map[string]any{
		"documentId": document["documentId"],
		"revisionId": document["revisionId"],
		"tabs": []any{map[string]any{
			"tabProperties": map[string]any{"tabId": tabID, "title": title, "index": 0},
			"documentTab":   map[string]any{"body": document["body"]},
		}},
	}
}

func docsPreviewPlainDocument(text, revision string) map[string]any {
	elements := []any{map[string]any{
		"startIndex": 1,
		"endIndex":   1 + utf16Len(text),
		"textRun":    map[string]any{"content": text},
	}}
	content := []any{map[string]any{
		"startIndex": 1,
		"endIndex":   1 + utf16Len(text),
		"paragraph":  map[string]any{"elements": elements},
	}}
	return map[string]any{
		"documentId": "doc1",
		"revisionId": revision,
		"body":       map[string]any{"content": content},
	}
}

func docsPreviewSuggestedDocument(before, find, replacement, suggestionID, revision string) map[string]any {
	byteIndex := strings.Index(before, find)
	if byteIndex < 0 {
		panic("test fixture find text missing")
	}
	prefix := before[:byteIndex]
	suffix := before[byteIndex+len(find):]
	index := int64(1)
	elements := make([]any, 0, 4)
	appendRun := func(text string, insertion, deletion bool) {
		if text == "" {
			return
		}
		start := index
		index += utf16Len(text)
		run := map[string]any{"content": text}
		if insertion {
			run["suggestedInsertionIds"] = []string{suggestionID}
		}
		if deletion {
			run["suggestedDeletionIds"] = []string{suggestionID}
		}
		elements = append(elements, map[string]any{
			"startIndex": start,
			"endIndex":   index,
			"textRun":    run,
		})
	}
	appendRun(prefix, false, false)
	appendRun(find, false, true)
	appendRun(replacement, true, false)
	appendRun(suffix, false, false)
	content := []any{map[string]any{
		"startIndex": 1,
		"endIndex":   index,
		"paragraph":  map[string]any{"elements": elements},
	}}
	return map[string]any{
		"documentId": "doc1",
		"revisionId": revision,
		"body":       map[string]any{"content": content},
	}
}

type docsPreviewTestReplacement struct {
	find        string
	replacement string
	insertionID string
	deletionID  string
}

func docsPreviewSuggestedDocumentWithReplacements(
	before string,
	replacements []docsPreviewTestReplacement,
	revision string,
) map[string]any {
	index := int64(1)
	cursor := 0
	elements := make([]any, 0, len(replacements)*3+1)
	appendRun := func(text, insertionID, deletionID string) {
		if text == "" {
			return
		}
		start := index
		index += utf16Len(text)
		run := map[string]any{"content": text}
		if insertionID != "" {
			run["suggestedInsertionIds"] = []string{insertionID}
		}
		if deletionID != "" {
			run["suggestedDeletionIds"] = []string{deletionID}
		}
		elements = append(elements, map[string]any{
			"startIndex": start,
			"endIndex":   index,
			"textRun":    run,
		})
	}

	for _, replacement := range replacements {
		relativeIndex := strings.Index(before[cursor:], replacement.find)
		if relativeIndex < 0 {
			panic("test fixture replacement text missing or out of order")
		}
		byteIndex := cursor + relativeIndex
		appendRun(before[cursor:byteIndex], "", "")
		appendRun(replacement.find, "", replacement.deletionID)
		appendRun(replacement.replacement, replacement.insertionID, "")
		cursor = byteIndex + len(replacement.find)
	}
	appendRun(before[cursor:], "", "")

	content := []any{map[string]any{
		"startIndex": 1,
		"endIndex":   index,
		"paragraph":  map[string]any{"elements": elements},
	}}
	return map[string]any{
		"documentId": "doc1",
		"revisionId": revision,
		"body":       map[string]any{"content": content},
	}
}

func (f *docsPreviewMutationFixture) commandContext(t *testing.T, stdout, stderr io.Writer) context.Context {
	t.Helper()
	ctx := newCmdRuntimeJSONOutputContext(t, stdout, stderr)
	ctx = withDocsTestHTTPClientFactory(ctx, func(context.Context, string) (*http.Client, error) {
		return &http.Client{Transport: docsPreviewRoundTripper(f.roundTrip)}, nil
	})
	return ctx
}

func (f *docsPreviewMutationFixture) roundTrip(request *http.Request) (*http.Response, error) {
	target, err := url.Parse(f.server.URL)
	if err != nil {
		return nil, err
	}
	cloned := request.Clone(request.Context())
	requestURL := *request.URL
	requestURL.Scheme = target.Scheme
	requestURL.Host = target.Host
	cloned.URL = &requestURL
	cloned.Host = target.Host
	return f.server.Client().Transport.RoundTrip(cloned)
}

func TestDocsSuggestionsCreateExactReplacement(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y world\n", "X")
	var stdout, stderr bytes.Buffer
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, &stdout, &stderr), &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fixture.postCount != 1 {
		t.Fatalf("postCount=%d", fixture.postCount)
	}
	if fixture.preflightCount != 1 {
		t.Fatalf("preflightCount=%d", fixture.preflightCount)
	}
	preflightControl := fixture.lastPreflight["writeControl"].(map[string]any)
	if preflightControl["writeMode"] != docsWriteModeSuggest || preflightControl["requiredRevisionId"] != "rev-1" {
		t.Fatalf("preflight writeControl=%#v", preflightControl)
	}
	probe := fixture.lastPreflight["requests"].([]any)[0].(map[string]any)["replaceAllText"].(map[string]any)
	marker := probe["containsText"].(map[string]any)["text"].(string)
	if !strings.HasPrefix(marker, docsPreviewProbePrefix) || probe["replaceText"] != marker+"x" {
		t.Fatalf("preflight probe=%#v", probe)
	}
	writeControl := fixture.lastBatch["writeControl"].(map[string]any)
	if writeControl["writeMode"] != docsWriteModeSuggest || writeControl["requiredRevisionId"] != "rev-preflight" {
		t.Fatalf("writeControl=%#v", writeControl)
	}
	requests := fixture.lastBatch["requests"].([]any)
	if len(requests) != 2 {
		t.Fatalf("requests=%#v", requests)
	}
	deleteRange := requests[0].(map[string]any)["deleteContentRange"].(map[string]any)["range"].(map[string]any)
	if deleteRange["startIndex"] != float64(7) || deleteRange["endIndex"] != float64(8) {
		t.Fatalf("delete range=%#v", deleteRange)
	}
	insert := requests[1].(map[string]any)["insertText"].(map[string]any)
	if insert["text"] != "X" || insert["location"].(map[string]any)["index"] != float64(7) {
		t.Fatalf("insert=%#v", insert)
	}

	var result docsSuggestionCreateResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if !result.Verified || len(result.SuggestionIDs) != 1 || result.SuggestionIDs[0] != "suggest.1" {
		t.Fatalf("result=%#v", result)
	}
	if result.RequiredRevisionID != "rev-preflight" {
		t.Fatalf("requiredRevisionId=%q", result.RequiredRevisionID)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr=%q", stderr.String())
	}
}

func TestDocsSuggestionsCreateVerifiesIDsOmittedFromMutationResponse(t *testing.T) {
	const (
		before            = "First Y; second Z\n"
		existingID        = "suggest.1"
		newInsertionID    = "suggest.2.insert"
		newDeletionID     = "suggest.2.delete"
		baselineRevision  = "rev-1"
		committedRevision = "rev-2"
	)

	baselineInline := docsPreviewSuggestedDocumentWithReplacements(before, []docsPreviewTestReplacement{
		{find: "Y", replacement: "X", insertionID: existingID, deletionID: existingID},
	}, baselineRevision)
	committedInline := docsPreviewSuggestedDocumentWithReplacements(before, []docsPreviewTestReplacement{
		{find: "Y", replacement: "X", insertionID: existingID, deletionID: existingID},
		{find: "Z", replacement: "Q", insertionID: newInsertionID, deletionID: newDeletionID},
	}, committedRevision)
	baselineAccepted := docsPreviewPlainDocument("First X; second Z\n", baselineRevision)
	committedAccepted := docsPreviewPlainDocument("First X; second Q\n", committedRevision)
	rejected := docsPreviewPlainDocument(before, committedRevision)

	mutated := false
	postCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if request.Method == http.MethodGet && request.URL.Path == "/v1/documents/doc1" {
			mode := request.URL.Query().Get("suggestionsViewMode")
			var document map[string]any
			switch {
			case !mutated && mode == docsSuggestionsInline:
				document = baselineInline
			case !mutated && mode == docsSuggestionsAccepted:
				document = baselineAccepted
			case !mutated:
				document = docsPreviewPlainDocument(before, baselineRevision)
			case mode == docsSuggestionsInline:
				document = committedInline
			case mode == docsSuggestionsAccepted:
				document = committedAccepted
			default:
				document = rejected
			}
			_ = json.NewEncoder(w).Encode(document)
			return
		}
		if request.Method == http.MethodPost && request.URL.Path == "/v1/documents/doc1:batchUpdate" {
			var batch map[string]any
			if err := json.NewDecoder(request.Body).Decode(&batch); err != nil {
				t.Fatalf("decode batch update: %v", err)
			}
			requests, _ := batch["requests"].([]any)
			if docsPreviewTestBatchIsProbe(requests) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"documentId":          "doc1",
					"replies":             []any{map[string]any{"replaceAllText": map[string]any{}}},
					"writeControl":        map[string]any{"requiredRevisionId": "rev-preflight"},
					"suggestionResponses": []any{map[string]any{}},
					"commentUpdateState":  docsCommentsNoUpdates,
				})
				return
			}

			postCount++
			mutated = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"documentId": "doc1",
				"suggestionResponses": []any{
					map[string]any{"createdSuggestionIds": []string{newInsertionID}},
					map[string]any{},
				},
				"commentUpdateState": docsCommentsAllSaved,
			})
			return
		}
		http.NotFound(w, request)
	}))
	t.Cleanup(server.Close)

	var stdout bytes.Buffer
	ctx := newCmdRuntimeJSONOutputContext(t, &stdout, io.Discard)
	ctx = withDocsTestHTTPClientFactory(ctx, func(context.Context, string) (*http.Client, error) {
		return &http.Client{Transport: docsPreviewRoundTripper(func(request *http.Request) (*http.Response, error) {
			target, err := url.Parse(server.URL)
			if err != nil {
				return nil, err
			}
			cloned := request.Clone(request.Context())
			clonedURL := *request.URL
			clonedURL.Scheme = target.Scheme
			clonedURL.Host = target.Host
			cloned.URL = &clonedURL
			cloned.Host = target.Host
			return server.Client().Transport.RoundTrip(cloned)
		})}, nil
	})

	err := runKong(
		t,
		&DocsSuggestionsCreateCmd{},
		[]string{"doc1", "--find", "Z", "--replace", "Q"},
		ctx,
		&RootFlags{Account: "a@b.com"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if postCount != 1 {
		t.Fatalf("postCount=%d", postCount)
	}
	var result docsSuggestionCreateResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if !result.Verified || len(result.SuggestionIDs) != 2 ||
		result.SuggestionIDs[0] != newDeletionID || result.SuggestionIDs[1] != newInsertionID {
		t.Fatalf("result=%#v", result)
	}
}

func TestDocsVerifiedSuggestionIDsFailsClosedWithoutBothReplacementSides(t *testing.T) {
	t.Parallel()

	const (
		insertionID = "suggest.2.insert"
		deletionID  = "suggest.2.delete"
	)
	match := docsedit.TextRange{StartIndex: 20, EndIndex: 21}
	preexistingIDs := map[string]struct{}{"suggest.1": {}}
	tests := []struct {
		name    string
		items   []docsSuggestionListItem
		wantErr string
	}{
		{
			name: "missing deletion",
			items: []docsSuggestionListItem{
				{SuggestionID: insertionID, Kind: "insertion", Segment: "body", StartIndex: 20, EndIndex: 21, Text: "Q"},
			},
			wantErr: "requested deletion",
		},
		{
			name: "missing insertion",
			items: []docsSuggestionListItem{
				{SuggestionID: deletionID, Kind: "deletion", Segment: "body", StartIndex: 20, EndIndex: 21, Text: "Z"},
			},
			wantErr: "requested insertion",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := docsVerifiedSuggestionIDs(
				test.items,
				[]string{insertionID},
				preexistingIDs,
				"Z",
				"Q",
				match,
			)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestDocsSuggestionsCreateUsesUTF16Indexes(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "A🐢 Y\n", "X")
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requests := fixture.lastBatch["requests"].([]any)
	deleteRange := requests[0].(map[string]any)["deleteContentRange"].(map[string]any)["range"].(map[string]any)
	if deleteRange["startIndex"] != float64(5) || deleteRange["endIndex"] != float64(6) {
		t.Fatalf("UTF-16 range=%#v", deleteRange)
	}
}

func TestDocsSuggestionsCreateSupportsSuggestedDeletion(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Delete Y now\n", "")
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace="}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if requests := fixture.lastBatch["requests"].([]any); len(requests) != 1 {
		t.Fatalf("requests=%#v", requests)
	}
}

func TestDocsSuggestionsCreateTargetsTabByTitle(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.tabID = "t.second"
	fixture.tabTitle = "Second"
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X", "--tab", "Second"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requests := fixture.lastBatch["requests"].([]any)
	deleteRange := requests[0].(map[string]any)["deleteContentRange"].(map[string]any)["range"].(map[string]any)
	insertLocation := requests[1].(map[string]any)["insertText"].(map[string]any)["location"].(map[string]any)
	if deleteRange["tabId"] != "t.second" || insertLocation["tabId"] != "t.second" {
		t.Fatalf("delete=%#v insert=%#v", deleteRange, insertLocation)
	}
}

func TestDocsSuggestionsCreateRejectsRevisionDriftBeforeWrite(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.revisionDrift = true
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "revision changed") {
		t.Fatalf("error=%v", err)
	}
	if fixture.postCount != 0 {
		t.Fatalf("unexpected postCount=%d", fixture.postCount)
	}
}

func TestDocsSuggestionsCreateRejectsAmbiguousMatch(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Y then Y\n", "X")
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "matched 2 ranges") {
		t.Fatalf("error=%v", err)
	}
	if fixture.postCount != 0 {
		t.Fatalf("unexpected postCount=%d", fixture.postCount)
	}
}

func TestDocsSuggestionsCreateRejectsExistingSuggestionIntersection(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.existingTarget = true
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "intersects existing suggestion") {
		t.Fatalf("error=%v", err)
	}
	if fixture.postCount != 0 {
		t.Fatalf("unexpected postCount=%d", fixture.postCount)
	}
}

func TestDocsSuggestionsCreateFailsClosedWhenPreviewUnavailable(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.previewEnabled = false
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "Preview is not active") || !strings.Contains(err.Error(), "target mutation was not sent") {
		t.Fatalf("error=%v", err)
	}
	if fixture.mutated {
		t.Fatal("preview denial unexpectedly mutated document")
	}
	if fixture.preflightCount != 1 || fixture.postCount != 0 {
		t.Fatalf("preflight=%d post=%d", fixture.preflightCount, fixture.postCount)
	}
}

func TestDocsSuggestionsCreateFailsClosedWhenPreviewPreflightDenied(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.postStatus = http.StatusForbidden
	fixture.previewEnabled = false
	client := &http.Client{Transport: docsPreviewRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return fixture.roundTrip(request)
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Status:     "403 Forbidden",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"preview denied"}}`)),
			Request:    request,
		}, nil
	})}
	ctx := newCmdRuntimeJSONOutputContext(t, io.Discard, io.Discard)
	ctx = withDocsTestHTTPClientFactory(ctx, func(context.Context, string) (*http.Client, error) { return client, nil })
	err := runKong(t, &DocsSuggestionsCreateCmd{}, []string{"doc1", "--find", "Y", "--replace", "X"}, ctx, &RootFlags{Account: "a@b.com"})
	var previewErr *docsPreviewHTTPError
	if !errors.As(err, &previewErr) || !strings.Contains(err.Error(), "target mutation was not sent") {
		t.Fatalf("error=%T %v", err, err)
	}
}

func TestDocsSuggestionsCreateReportsPartialFailureWithoutRetry(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	fixture.partialState = "ALL_FAILED_UNKNOWN_REASON"
	cmd := &DocsSuggestionsCreateCmd{}
	err := runKong(t, cmd, []string{"doc1", "--find", "Y", "--replace", "X"}, fixture.commandContext(t, io.Discard, io.Discard), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "partially committed") {
		t.Fatalf("error=%v", err)
	}
	if fixture.postCount != 1 {
		t.Fatalf("postCount=%d", fixture.postCount)
	}
}

type docsPreviewRoundTripper func(*http.Request) (*http.Response, error)

func (f docsPreviewRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestDocsSuggestionsCreateRecoversAfterAmbiguousTransportError(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Hello Y\n", "X")
	var stdout bytes.Buffer
	ctx := newCmdRuntimeJSONOutputContext(t, &stdout, io.Discard)
	ctx = withDocsTestHTTPClientFactory(ctx, func(context.Context, string) (*http.Client, error) {
		return &http.Client{Transport: docsPreviewRoundTripper(func(request *http.Request) (*http.Response, error) {
			if request.Method == http.MethodGet {
				return fixture.roundTrip(request)
			}
			data, _ := io.ReadAll(request.Body)
			var body map[string]any
			_ = json.Unmarshal(data, &body)
			if requests, _ := body["requests"].([]any); docsPreviewTestBatchIsProbe(requests) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"documentId":"doc1","replies":[{"replaceAllText":{}}],"writeControl":{"requiredRevisionId":"rev-preflight"},"suggestionResponses":[{}],"commentUpdateState":"NO_UPDATES_REQUESTED"}`)),
					Request:    request,
				}, nil
			}
			fixture.mutated = true
			return nil, errors.New("connection reset after write")
		})}, nil
	})
	err := runKong(t, &DocsSuggestionsCreateCmd{}, []string{"doc1", "--find", "Y", "--replace", "X"}, ctx, &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var result docsSuggestionCreateResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if !result.Verified || !result.Recovered {
		t.Fatalf("result=%#v", result)
	}
}

func TestDocsCommentsAddExactRangePreview(t *testing.T) {
	fixture := newDocsPreviewMutationFixture(t, "Review Y please\n", "")
	fixture.commentReply = true
	var stdout bytes.Buffer
	cmd := &DocsCommentsAddCmd{}
	err := runKong(t, cmd, []string{"doc1", "Use X", "--find", "Y", "--assignee", "reviewer@example.com"}, fixture.commandContext(t, &stdout, io.Discard), &RootFlags{Account: "a@b.com"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	writeControl := fixture.lastBatch["writeControl"].(map[string]any)
	if _, ok := writeControl["writeMode"]; ok {
		t.Fatalf("comment request unexpectedly set writeMode: %#v", writeControl)
	}
	request := fixture.lastBatch["requests"].([]any)[0].(map[string]any)["insertComment"].(map[string]any)
	if request["content"] != "Use X" || request["assigneeEmailAddress"] != "reviewer@example.com" {
		t.Fatalf("insertComment=%#v", request)
	}
	anchor := request["range"].(map[string]any)
	if anchor["startIndex"] != float64(8) || anchor["endIndex"] != float64(9) {
		t.Fatalf("range=%#v", anchor)
	}
	var result docsExactRangeCommentResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if result.CommentID != "comment.1" || !result.ExactRange || result.CommentUpdateState != docsCommentsAllSaved {
		t.Fatalf("result=%#v", result)
	}
}

func TestDocsPreviewHTTPClientIsRequired(t *testing.T) {
	_, err := executeDocsPreviewBatchUpdate(context.Background(), nil, nil, "doc1", docsPreviewBatchUpdateRequest{})
	if err == nil || !strings.Contains(err.Error(), "HTTP client is required") {
		t.Fatalf("error=%v", err)
	}
}
