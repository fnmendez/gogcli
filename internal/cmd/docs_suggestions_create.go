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

const (
	docsSuggestionsInline   = "SUGGESTIONS_INLINE"
	docsSuggestionsRejected = "PREVIEW_WITHOUT_SUGGESTIONS"
	docsSuggestionsAccepted = "PREVIEW_SUGGESTIONS_ACCEPTED"
	docsWriteModeSuggest    = "SUGGEST"
	docsCommentsAllSaved    = "ALL_SAVED"
	docsCommentsNoUpdates   = "NO_UPDATES_REQUESTED"
)

type DocsSuggestionsCreateCmd struct {
	DocID      string  `arg:"" name:"docId" help:"Google Doc ID or URL"`
	Find       string  `name:"find" required:"" help:"Exact existing text to replace"`
	Replace    string  `name:"replace" required:"" help:"Replacement text (may be empty)"`
	After      *string `name:"after" help:"Limit --find to one exact, case-sensitive HEADING_1..6 section in the document body (tables/TOC excluded)"`
	Occurrence *int    `name:"occurrence" help:"Replace the Nth exact occurrence (1-based); required when text is ambiguous"`
	Tab        string  `name:"tab" help:"Target a specific tab by title or ID"`
}

type docsSuggestionCreateResult struct {
	DocumentID         string                   `json:"documentId"`
	SuggestionIDs      []string                 `json:"suggestionIds"`
	Find               string                   `json:"find"`
	Replace            string                   `json:"replace"`
	Match              docsedit.TextRange       `json:"match"`
	SectionScope       *docsedit.HeadingSection `json:"sectionScope,omitempty"`
	TabID              string                   `json:"tabId,omitempty"`
	RequiredRevisionID string                   `json:"requiredRevisionId"`
	Verified           bool                     `json:"verified"`
	Recovered          bool                     `json:"recoveredAfterTransportError,omitempty"`
}

type docsSuggestionBaseline struct {
	inline        *docsLoadedTarget
	rejectedText  string
	acceptedText  string
	match         docsedit.TextRange
	section       *docsedit.HeadingSection
	preexistingID map[string]struct{}
}

func (c *DocsSuggestionsCreateCmd) Run(ctx context.Context, flags *RootFlags) error {
	documentID := normalizeGoogleID(strings.TrimSpace(c.DocID))
	if documentID == "" {
		return usage("empty docId")
	}
	if c.Find == "" {
		return usage("empty --find")
	}
	if c.Find == c.Replace {
		return usage("--find and --replace must differ")
	}
	if c.After != nil && *c.After == "" {
		return usage("empty --after")
	}
	if c.Occurrence != nil && *c.Occurrence <= 0 {
		return usage("--occurrence must be > 0")
	}
	c.Tab = strings.TrimSpace(c.Tab)

	client, docsSvc, err := requireDocsPreviewService(ctx, flags)
	if err != nil {
		return err
	}
	baseline, err := c.loadBaseline(ctx, docsSvc, documentID)
	if err != nil {
		return err
	}

	dryRun := map[string]any{
		"document_id":          documentID,
		"find":                 c.Find,
		"replace":              c.Replace,
		"match":                baseline.match,
		"tab_id":               baseline.inline.tabID,
		"required_revision_id": baseline.inline.full.RevisionId,
	}
	if baseline.section != nil {
		dryRun["after"] = *c.After
		dryRun["section_scope"] = baseline.section
	}
	if dryRunErr := dryRunExit(ctx, flags, "docs.suggestions.create", dryRun); dryRunErr != nil {
		return dryRunErr
	}

	requests, err := buildDocsSuggestedReplacementRequests(baseline.match, c.Replace, baseline.inline.tabID)
	if err != nil {
		return err
	}
	writeRevisionID, err := requireDocsPreviewEnabled(ctx, client, docsSvc, documentID, baseline.inline.full.RevisionId)
	if err != nil {
		return err
	}
	response, requestErr := executeDocsPreviewBatchUpdate(ctx, client, docsSvc, documentID, docsPreviewBatchUpdateRequest{
		Requests: requests,
		WriteControl: docsPreviewWriteControl{
			WriteMode:          docsWriteModeSuggest,
			RequiredRevisionID: writeRevisionID,
		},
	})
	if requestErr != nil {
		var previewHTTPError *docsPreviewHTTPError
		if errors.As(requestErr, &previewHTTPError) {
			return requestErr
		}
		result, verifyErr := c.verify(ctx, docsSvc, documentID, baseline, nil)
		if verifyErr == nil {
			result.Recovered = true
			return writeDocsSuggestionCreateResult(ctx, result)
		}
		return requestErr
	}
	if response.CommentUpdateState != docsCommentsAllSaved {
		return fmt.Errorf(
			"docs API returned commentUpdateState=%q; document changes may have partially committed and must be inspected before retrying",
			response.CommentUpdateState,
		)
	}
	if len(response.SuggestionResponses) != len(requests) {
		return fmt.Errorf(
			"docs API returned %d suggestion responses for %d updates; the suggestion may have committed, so inspect it before retrying",
			len(response.SuggestionResponses),
			len(requests),
		)
	}
	affectedIDs := response.affectedSuggestionIDs()
	if len(affectedIDs) == 0 {
		return errors.New("docs API reported no created or updated suggestion IDs; the suggestion may have committed, so inspect it before retrying")
	}
	result, err := c.verify(ctx, docsSvc, documentID, baseline, affectedIDs)
	if err != nil {
		return fmt.Errorf("suggestion may have committed but post-write verification failed; do not retry blindly: %w", err)
	}
	result.RequiredRevisionID = writeRevisionID
	return writeDocsSuggestionCreateResult(ctx, result)
}

func (c *DocsSuggestionsCreateCmd) loadBaseline(
	ctx context.Context,
	svc *docs.Service,
	documentID string,
) (*docsSuggestionBaseline, error) {
	inline, err := loadDocsSuggestionView(ctx, svc, documentID, c.Tab, docsSuggestionsInline)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(inline.full.RevisionId) == "" {
		return nil, errors.New("document response did not include a revision ID; refusing an unpinned suggestion write")
	}

	var rejected *docsLoadedTarget
	var accepted *docsLoadedTarget
	var section *docsedit.HeadingSection
	if c.After != nil {
		rejected, accepted, err = loadDocsComparisonViews(ctx, svc, documentID, inline)
		if err != nil {
			return nil, err
		}
		section, err = resolveStableDocsHeadingSection(*c.After, inline, rejected, accepted)
		if err != nil {
			return nil, err
		}
	}
	matches := docsedit.FindTextRanges(inline.target, c.Find, docsedit.SearchOptions{
		MatchCase:          true,
		RequireTextSegment: true,
		TabID:              inline.tabID,
	})
	if section != nil {
		matches = docsedit.FilterTextRanges(matches, *section)
		if len(matches) == 0 {
			return nil, fmt.Errorf("exact text was not found in section under heading %q", section.Heading)
		}
	}
	items := enumerateDocsSuggestions(inline.target)
	if scopeErr := rejectSuggestedHeadingScope(items, section); scopeErr != nil {
		return nil, scopeErr
	}
	match, err := selectDocsExactMatch(matches, c.Occurrence)
	if err != nil {
		return nil, err
	}
	if intersecting := docsSuggestionsIntersectingRange(items, match); len(intersecting) > 0 {
		return nil, fmt.Errorf(
			"target range intersects existing suggestion %s; resolve it or choose another occurrence",
			intersecting[0].SuggestionID,
		)
	}

	if rejected == nil || accepted == nil {
		rejected, accepted, err = loadDocsComparisonViews(ctx, svc, documentID, inline)
		if err != nil {
			return nil, err
		}
	}

	preexisting := make(map[string]struct{})
	for _, item := range items {
		preexisting[item.SuggestionID] = struct{}{}
	}
	return &docsSuggestionBaseline{
		inline:        inline,
		rejectedText:  docsPlainText(rejected.target, 0),
		acceptedText:  docsPlainText(accepted.target, 0),
		match:         match,
		section:       section,
		preexistingID: preexisting,
	}, nil
}

func (c *DocsSuggestionsCreateCmd) verify(
	ctx context.Context,
	svc *docs.Service,
	documentID string,
	baseline *docsSuggestionBaseline,
	affectedIDs []string,
) (docsSuggestionCreateResult, error) {
	inline, err := loadDocsSuggestionView(ctx, svc, documentID, baseline.inline.tabID, docsSuggestionsInline)
	if err != nil {
		return docsSuggestionCreateResult{}, fmt.Errorf("verify inline suggestions: %w", err)
	}
	rejected, err := loadDocsSuggestionView(ctx, svc, documentID, baseline.inline.tabID, docsSuggestionsRejected)
	if err != nil {
		return docsSuggestionCreateResult{}, fmt.Errorf("verify rejected preview: %w", err)
	}
	accepted, err := loadDocsSuggestionView(ctx, svc, documentID, baseline.inline.tabID, docsSuggestionsAccepted)
	if err != nil {
		return docsSuggestionCreateResult{}, fmt.Errorf("verify accepted preview: %w", err)
	}
	if got := docsPlainText(rejected.target, 0); got != baseline.rejectedText {
		return docsSuggestionCreateResult{}, errors.New("verification failed: rejected preview changed; the original text was not preserved")
	}
	if got := docsPlainText(accepted.target, 0); !docsTextIsSingleReplacement(baseline.acceptedText, got, c.Find, c.Replace) {
		return docsSuggestionCreateResult{}, errors.New("verification failed: accepted preview is not exactly the requested replacement")
	}

	items := enumerateDocsSuggestions(inline.target)
	verifiedIDs, err := docsVerifiedSuggestionIDs(
		items,
		affectedIDs,
		baseline.preexistingID,
		c.Find,
		c.Replace,
		baseline.match,
	)
	if err != nil {
		return docsSuggestionCreateResult{}, err
	}

	return docsSuggestionCreateResult{
		DocumentID:         documentID,
		SuggestionIDs:      verifiedIDs,
		Find:               c.Find,
		Replace:            c.Replace,
		Match:              baseline.match,
		SectionScope:       baseline.section,
		TabID:              baseline.inline.tabID,
		RequiredRevisionID: baseline.inline.full.RevisionId,
		Verified:           true,
	}, nil
}

func docsVerifiedSuggestionIDs(
	items []docsSuggestionListItem,
	affectedIDs []string,
	preexistingIDs map[string]struct{},
	find string,
	replacement string,
	match docsedit.TextRange,
) ([]string, error) {
	observedIDs := docsNewSuggestionIDs(items, preexistingIDs)
	candidateIDs := sortedUniqueStrings(append(append([]string(nil), affectedIDs...), observedIDs...))
	if len(candidateIDs) == 0 {
		return nil, errors.New("verification failed: no new suggestion thread was found")
	}
	verifiedIDs := docsSuggestionTextIDs(items, candidateIDs, "deletion", find, match.StartIndex, match.EndIndex)
	if len(verifiedIDs) == 0 {
		return nil, errors.New("verification failed: requested deletion is not represented by the candidate suggestion IDs")
	}
	if replacement != "" {
		insertionIDs := docsSuggestionTextIDs(items, candidateIDs, "insertion", replacement, match.StartIndex, match.EndIndex)
		if len(insertionIDs) == 0 {
			return nil, errors.New("verification failed: requested insertion is not represented by the candidate suggestion IDs")
		}
		verifiedIDs = sortedUniqueStrings(append(verifiedIDs, insertionIDs...))
	}
	return verifiedIDs, nil
}

func loadDocsSuggestionView(
	ctx context.Context,
	svc *docs.Service,
	documentID string,
	tabQuery string,
	viewMode string,
) (*docsLoadedTarget, error) {
	call := svc.Documents.Get(documentID).SuggestionsViewMode(viewMode).Context(ctx)
	if tabQuery != "" {
		call = call.IncludeTabsContent(true)
	}
	doc, err := call.Do()
	if err != nil {
		if isDocsNotFound(err) {
			return nil, fmt.Errorf("doc not found or not a Google Doc (id=%s)", documentID)
		}
		return nil, err
	}
	if doc == nil {
		return nil, errors.New("doc not found")
	}
	if tabQuery == "" {
		return &docsLoadedTarget{full: doc, target: doc}, nil
	}
	tab, err := findTab(flattenTabs(doc.Tabs), tabQuery)
	if err != nil {
		return nil, err
	}
	projected, err := projectRawDocumentTab(doc, tab)
	if err != nil {
		return nil, err
	}
	tabID := ""
	if tab.TabProperties != nil {
		tabID = strings.TrimSpace(tab.TabProperties.TabId)
	}
	if tabID == "" {
		return nil, fmt.Errorf("tab has no ID: %s", tabQuery)
	}
	return &docsLoadedTarget{full: doc, target: projected, tabID: tabID}, nil
}

func selectDocsExactMatch(matches []docsedit.TextRange, occurrence *int) (docsedit.TextRange, error) {
	if len(matches) == 0 {
		return docsedit.TextRange{}, errors.New("exact text was not found")
	}
	if occurrence == nil {
		if len(matches) > 1 {
			return docsedit.TextRange{}, fmt.Errorf("exact text matched %d ranges; pass --occurrence to choose one", len(matches))
		}
		return matches[0], nil
	}
	if *occurrence > len(matches) {
		return docsedit.TextRange{}, fmt.Errorf("--occurrence %d exceeds %d exact matches", *occurrence, len(matches))
	}
	return matches[*occurrence-1], nil
}

func buildDocsSuggestedReplacementRequests(match docsedit.TextRange, replacement, tabID string) ([]json.RawMessage, error) {
	requests := make([]json.RawMessage, 0, 2)
	deleteRequest, err := marshalGeneratedDocsPreviewRequest(&docs.Request{
		DeleteContentRange: &docs.DeleteContentRangeRequest{Range: &docs.Range{
			StartIndex: match.StartIndex,
			EndIndex:   match.EndIndex,
			TabId:      tabID,
		}},
	})
	if err != nil {
		return nil, err
	}
	requests = append(requests, deleteRequest)
	if replacement == "" {
		return requests, nil
	}
	insertRequest, err := marshalGeneratedDocsPreviewRequest(&docs.Request{
		InsertText: &docs.InsertTextRequest{
			Location: &docs.Location{Index: match.StartIndex, TabId: tabID},
			Text:     replacement,
		},
	})
	if err != nil {
		return nil, err
	}
	return append(requests, insertRequest), nil
}

func docsSuggestionsIntersectingRange(items []docsSuggestionListItem, match docsedit.TextRange) []docsSuggestionListItem {
	var result []docsSuggestionListItem
	for _, item := range items {
		if item.Segment != "body" {
			continue
		}
		if item.StartIndex == item.EndIndex {
			if item.StartIndex >= match.StartIndex && item.StartIndex < match.EndIndex {
				result = append(result, item)
			}
			continue
		}
		if item.StartIndex < match.EndIndex && item.EndIndex > match.StartIndex {
			result = append(result, item)
		}
	}
	return result
}

func docsTextIsSingleReplacement(before, after, oldText, newText string) bool {
	if before == after || oldText == newText {
		return false
	}
	for offset := 0; offset <= len(before); {
		index := strings.Index(before[offset:], oldText)
		if index < 0 {
			return false
		}
		index += offset
		if before[:index]+newText+before[index+len(oldText):] == after {
			return true
		}
		offset = index + len(oldText)
	}
	return false
}

func docsNewSuggestionIDs(items []docsSuggestionListItem, before map[string]struct{}) []string {
	var result []string
	for _, item := range items {
		if _, existed := before[item.SuggestionID]; !existed {
			result = append(result, item.SuggestionID)
		}
	}
	return sortedUniqueStrings(result)
}

func docsSuggestionTextIDs(items []docsSuggestionListItem, ids []string, kind, text string, startIndex, endIndex int64) []string {
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}
	byID := make(map[string]string)
	for _, item := range items {
		if _, ok := wanted[item.SuggestionID]; !ok || item.Kind != kind {
			continue
		}
		if item.StartIndex < startIndex-1 || item.StartIndex > endIndex+utf16Len(text)+1 {
			continue
		}
		byID[item.SuggestionID] += item.Text
	}
	var result []string
	for id, value := range byID {
		if value == text || strings.Contains(value, text) {
			result = append(result, id)
		}
	}
	return sortedUniqueStrings(result)
}

func writeDocsSuggestionCreateResult(ctx context.Context, result docsSuggestionCreateResult) error {
	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), result)
	}
	u := ui.FromContext(ctx)
	u.Out().Linef("documentId\t%s", result.DocumentID)
	u.Out().Linef("suggestionIds\t%s", strings.Join(result.SuggestionIDs, ","))
	u.Out().Linef("range\t%d:%d", result.Match.StartIndex, result.Match.EndIndex)
	if result.SectionScope != nil {
		u.Out().Linef("after\t%s", docsTSVField(result.SectionScope.Heading))
		u.Out().Linef(
			"sectionRange\t%d:%d",
			result.SectionScope.ContentRange.StartIndex,
			result.SectionScope.ContentRange.EndIndex,
		)
	}
	if result.TabID != "" {
		u.Out().Linef("tabId\t%s", result.TabID)
	}
	u.Out().Linef("verified\t%t", result.Verified)
	if result.Recovered {
		u.Out().Linef("recoveredAfterTransportError\ttrue")
	}
	return nil
}
