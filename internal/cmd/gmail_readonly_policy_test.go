package cmd

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/api/calendar/v3"
	"google.golang.org/api/gmail/v1"

	"github.com/openclaw/gogcli/internal/app"
	"github.com/openclaw/gogcli/internal/config"
	"github.com/openclaw/gogcli/internal/googleapi"
)

func TestExecuteGmailReadOnlyPolicyReachesGmailAliases(t *testing.T) {
	store := config.NewConfigStore(config.Layout{ConfigDir: t.TempDir()})
	if err := store.Write(config.File{GmailReadOnly: true}); err != nil {
		t.Fatalf("write config: %v", err)
	}

	wantErr := errors.New("stop after Gmail policy capture")
	for _, command := range []string{"gmail", "mail", "email"} {
		t.Run(command, func(t *testing.T) {
			runtime := &app.Runtime{
				Config: store,
				Services: app.Services{
					Gmail: func(ctx context.Context, _ string) (*gmail.Service, error) {
						if !googleapi.GmailReadOnly(ctx) {
							t.Fatal("Gmail service context is missing gmail_readonly")
						}
						return nil, wantErr
					},
				},
			}

			result := executeWithTestRuntime(t, []string{"--account", "user@example.com", command, "labels", "list"}, runtime)
			if !errors.Is(result.err, wantErr) {
				t.Fatalf("error = %v, want %v", result.err, wantErr)
			}
		})
	}
}

func TestExecuteGmailReadOnlyPolicyDoesNotReachCalendar(t *testing.T) {
	store := config.NewConfigStore(config.Layout{ConfigDir: t.TempDir()})
	if err := store.Write(config.File{GmailReadOnly: true}); err != nil {
		t.Fatalf("write config: %v", err)
	}

	wantErr := errors.New("stop after Calendar policy capture")
	runtime := &app.Runtime{
		Config: store,
		Services: app.Services{
			Calendar: func(ctx context.Context, _ string) (*calendar.Service, error) {
				if googleapi.GmailReadOnly(ctx) {
					t.Fatal("Calendar service context unexpectedly inherited gmail_readonly")
				}
				return nil, wantErr
			},
		},
	}

	result := executeWithTestRuntime(t, []string{"--account", "user@example.com", "calendar", "colors"}, runtime)
	if !errors.Is(result.err, wantErr) {
		t.Fatalf("error = %v, want %v", result.err, wantErr)
	}
}
