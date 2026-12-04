package attribution_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

func TestActorValidate(t *testing.T) {
	cases := []struct {
		name    string
		actor   attribution.Actor
		wantErr bool
	}{
		{
			name: "valid ai actor with minimal fields",
			actor: attribution.Actor{
				Kind:  attribution.KindAI,
				Agent: "claude-code",
				Model: "claude-opus-4-6",
			},
			wantErr: false,
		},
		{
			name: "valid ai actor with optional metadata",
			actor: attribution.Actor{
				Kind:      attribution.KindAI,
				Agent:     "codex-cli",
				Model:     "gpt-astra",
				Operator:  &attribution.Operator{Name: "Alice", Email: "alice@example.com"},
				SessionID: "sess-1",
				TaskID:    "TASK-9",
				Summary:   "add attribution parser",
				Timestamp: time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC),
			},
			wantErr: false,
		},
		{
			name: "ai actor missing agent",
			actor: attribution.Actor{
				Kind:  attribution.KindAI,
				Agent: "   ",
				Model: "claude-opus-4-6",
			},
			wantErr: true,
		},
		{
			name: "ai actor missing model",
			actor: attribution.Actor{
				Kind:  attribution.KindAI,
				Agent: "claude-code",
				Model: "",
			},
			wantErr: true,
		},
		{
			name: "valid human actor",
			actor: attribution.Actor{
				Kind:     attribution.KindHuman,
				Operator: &attribution.Operator{Name: "Bob", Email: "bob@example.com"},
			},
			wantErr: false,
		},
		{
			name: "valid unknown actor",
			actor: attribution.Actor{
				Kind: attribution.KindUnknown,
			},
			wantErr: false,
		},
		{
			name: "invalid kind",
			actor: attribution.Actor{
				Kind: attribution.Kind("bot"),
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.actor.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestBuildFileAttribution(t *testing.T) {
	t.Run("folds uniform single actor into whole-file shorthand", func(t *testing.T) {
		got := attribution.BuildFileAttribution([][]string{
			{"a1"},
			{"a1"},
			{"a1"},
		})
		want := attribution.FileAttribution{All: "a1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("folds uniform stack into whole-file stack shorthand", func(t *testing.T) {
		got := attribution.BuildFileAttribution([][]string{
			{"a1", "a1", "a2"},
			{"a1", "a2"},
		})
		want := attribution.FileAttribution{AllStack: []string{"a1", "a2"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("coalesces contiguous spans and omits unknown lines", func(t *testing.T) {
		got := attribution.BuildFileAttribution([][]string{
			{"a1"},
			{"a1"},
			nil,
			{"a1", "a2"},
			{"a1", "a2", "a2"},
			{},
			{"a2"},
		})
		want := attribution.FileAttribution{
			Spans: []attribution.Span{
				{Start: 1, End: 2, ActorID: "a1"},
				{Start: 4, End: 5, Stack: []string{"a1", "a2"}},
				{Start: 7, End: 7, ActorID: "a2"},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("returns empty attribution when all lines are unknown", func(t *testing.T) {
		got := attribution.BuildFileAttribution([][]string{nil, {}, nil})
		if !got.IsEmpty() {
			t.Fatalf("expected empty FileAttribution, got %+v", got)
		}
	})
}

func TestNoteDocRoundTripAndValidation(t *testing.T) {
	doc := attribution.NewNoteDoc()
	a1 := doc.PutActor(attribution.Actor{
		Kind:  attribution.KindAI,
		Agent: "claude-code",
		Model: "claude-opus-4-6",
	})
	a1Dup := doc.PutActor(attribution.Actor{
		Kind:  attribution.KindAI,
		Agent: "claude-code",
		Model: "claude-opus-4-6",
	})
	if a1 != a1Dup {
		t.Fatalf("expected identical actors to deduplicate, got %q and %q", a1, a1Dup)
	}
	a2 := doc.PutActor(attribution.Actor{
		Kind:  attribution.KindAI,
		Agent: "codex-cli",
		Model: "gpt-astra",
	})

	doc.Files["internal/auth/token.go"] = attribution.FileAttribution{All: a1}
	doc.Files["internal/auth/middleware.go"] = attribution.FileAttribution{
		Spans: []attribution.Span{
			{Start: 1, End: 10, ActorID: a1},
			{Start: 11, End: 15, Stack: []string{a1, a2}},
		},
	}

	raw, err := doc.EncodeJSON()
	if err != nil {
		t.Fatalf("EncodeJSON failed: %v", err)
	}

	decoded, err := attribution.DecodeJSON(raw)
	if err != nil {
		t.Fatalf("DecodeJSON failed: %v", err)
	}
	if !reflect.DeepEqual(decoded, doc) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, doc)
	}

	t.Run("rejects dangling actor reference", func(t *testing.T) {
		bad := attribution.NewNoteDoc()
		bad.Files["main.go"] = attribution.FileAttribution{All: "missing"}
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for missing actor reference")
		}
	})

	t.Run("rejects overlapping spans", func(t *testing.T) {
		bad := attribution.NewNoteDoc()
		id := bad.PutActor(attribution.Actor{Kind: attribution.KindHuman})
		bad.Files["main.go"] = attribution.FileAttribution{
			Spans: []attribution.Span{
				{Start: 1, End: 5, ActorID: id},
				{Start: 5, End: 8, ActorID: id},
			},
		}
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for overlapping spans")
		}
	})
}
