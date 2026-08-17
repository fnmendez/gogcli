package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/api/drive/v3"
)

func TestSheetsCreateCmd_ParentCreatesDirectlyInFolder(t *testing.T) {
	var driveCreateBody map[string]any
	driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/files" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("supportsAllDrives"); got != "true" {
			t.Fatalf("supportsAllDrives=%q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&driveCreateBody); err != nil {
			t.Fatalf("decode drive create: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "id2",
			"name":        "Budget",
			"mimeType":    "application/vnd.google-apps.spreadsheet",
			"parents":     []string{"folder123"},
			"webViewLink": "https://example.test/sheets/id2",
		})
	}))
	defer driveSrv.Close()

	sheetsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("Sheets API unexpectedly called: %s %s", r.Method, r.URL.String())
	}))
	defer sheetsSrv.Close()

	t.Setenv("GOG_ACCOUNT", "a@b.com")
	result := executeWithSheetsAndDriveTestServices(
		t,
		[]string{"--json", "sheets", "create", "Budget", "--parent", "folder123"},
		newSheetsServiceFromServer(t, sheetsSrv),
		newGoogleTestServiceWithEndpoint(t, driveSrv.Client(), driveSrv.URL+"/", drive.NewService),
	)
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	if got := driveCreateBody["name"]; got != "Budget" {
		t.Fatalf("name=%v", got)
	}
	if got := driveCreateBody["mimeType"]; got != "application/vnd.google-apps.spreadsheet" {
		t.Fatalf("mimeType=%v", got)
	}
	parents, ok := driveCreateBody["parents"].([]any)
	if !ok || len(parents) != 1 || parents[0] != "folder123" {
		t.Fatalf("parents=%#v", driveCreateBody["parents"])
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(result.stdout), &payload); err != nil {
		t.Fatalf("json.Unmarshal: %v\nstdout=%q", err, result.stdout)
	}
	if payload["spreadsheetId"] != "id2" || payload["parent"] != "folder123" {
		t.Fatalf("unexpected payload: %#v", payload)
	}
	if payload["createdInParent"] != true {
		t.Fatalf("createdInParent=%v", payload["createdInParent"])
	}
	if strings.TrimSpace(result.stderr) != "" {
		t.Fatalf("unexpected stderr=%q", result.stderr)
	}
}

func TestSheetsCreateCmd_ParentConfiguresNamedSheets(t *testing.T) {
	driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/files" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"id2","name":"Budget","webViewLink":"https://example.test/sheets/id2"}`))
	}))
	defer driveSrv.Close()

	var batch map[string]any
	sheetsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v4/spreadsheets/id2":
			_, _ = w.Write([]byte(`{"spreadsheetId":"id2","spreadsheetUrl":"https://example.test/sheets/id2","properties":{"title":"Budget"},"sheets":[{"properties":{"sheetId":7,"title":"Sheet1"}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v4/spreadsheets/id2:batchUpdate":
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Fatalf("decode batch update: %v", err)
			}
			_, _ = w.Write([]byte(`{"spreadsheetId":"id2"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer sheetsSrv.Close()

	t.Setenv("GOG_ACCOUNT", "a@b.com")
	result := executeWithSheetsAndDriveTestServices(
		t,
		[]string{"--json", "sheets", "create", "Budget", "--parent", "folder123", "--sheets", "Summary,Data"},
		newSheetsServiceFromServer(t, sheetsSrv),
		newGoogleTestServiceWithEndpoint(t, driveSrv.Client(), driveSrv.URL+"/", drive.NewService),
	)
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requests, ok := batch["requests"].([]any)
	if !ok || len(requests) != 2 {
		t.Fatalf("requests=%#v", batch["requests"])
	}
	rename := requests[0].(map[string]any)["updateSheetProperties"].(map[string]any)
	properties := rename["properties"].(map[string]any)
	if rename["fields"] != "title" || properties["sheetId"] != float64(7) || properties["title"] != "Summary" {
		t.Fatalf("rename request=%#v", rename)
	}
	add := requests[1].(map[string]any)["addSheet"].(map[string]any)
	if add["properties"].(map[string]any)["title"] != "Data" {
		t.Fatalf("add request=%#v", add)
	}
}

func TestSheetsCreateCmd_ParentConfigurationFailureReturnsCreatedID(t *testing.T) {
	driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"created-id","name":"Budget"}`))
	}))
	defer driveSrv.Close()
	sheetsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"forbidden"}}`))
	}))
	defer sheetsSrv.Close()

	t.Setenv("GOG_ACCOUNT", "a@b.com")
	result := executeWithSheetsAndDriveTestServices(
		t,
		[]string{"--json", "sheets", "create", "Budget", "--parent", "folder123", "--sheets", "Summary"},
		newSheetsServiceFromServer(t, sheetsSrv),
		newGoogleTestServiceWithEndpoint(t, driveSrv.Client(), driveSrv.URL+"/", drive.NewService),
	)
	if result.err == nil {
		t.Fatal("expected configuration error")
	}
	if got := result.err.Error(); !strings.Contains(got, "spreadsheet created-id was created in parent folder123") || !strings.Contains(got, "forbidden") {
		t.Fatalf("error=%q", got)
	}
}

func TestSheetsCreateCmd_WithoutParentUsesSheetsCreate(t *testing.T) {
	var createBody map[string]any
	sheetsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v4/spreadsheets" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&createBody); err != nil {
			t.Fatalf("decode sheets create: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"spreadsheetId":"root-id","spreadsheetUrl":"https://example.test/sheets/root-id","properties":{"title":"Budget"}}`))
	}))
	defer sheetsSrv.Close()
	driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("Drive API unexpectedly called: %s %s", r.Method, r.URL.String())
	}))
	defer driveSrv.Close()

	t.Setenv("GOG_ACCOUNT", "a@b.com")
	result := executeWithSheetsAndDriveTestServices(
		t,
		[]string{"--json", "sheets", "create", "Budget", "--sheets", "Summary,Data"},
		newSheetsServiceFromServer(t, sheetsSrv),
		newGoogleTestServiceWithEndpoint(t, driveSrv.Client(), driveSrv.URL+"/", drive.NewService),
	)
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	if createBody["properties"].(map[string]any)["title"] != "Budget" {
		t.Fatalf("create body=%#v", createBody)
	}
	if got := createBody["sheets"].([]any); len(got) != 2 {
		t.Fatalf("sheets=%#v", got)
	}
}
