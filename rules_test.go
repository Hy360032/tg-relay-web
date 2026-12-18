package main

import (
	"context"
	"strings"
	"testing"
)

func TestValidateRulesNormalizesAndRejects(t *testing.T) {
	rows, err := ValidateRules([]any{map[string]any{"source": "@TEST_1"}})
	if err != nil {
		t.Fatal(err)
	}
	r := rows[0]
	if r.Name != "规则 1" || r.Source != "@test_1" || !r.Enabled || !r.Direct || r.Target != "" {
		t.Fatalf("unexpected normalization: %+v", r)
	}
	if _, err := ValidateRules([]any{map[string]any{"source": "https://t.me/TeSt_1/"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateRules([]any{map[string]any{"source": "9", "target": "5"}, map[string]any{"source": "5", "target": "9"}}); err == nil {
		t.Fatal("cycle accepted")
	}
	for _, bad := range []any{
		map[string]any{"source": "0"},
		map[string]any{"source": "-100123", "target": "-10"},
		map[string]any{"source": "-100123", "include": "(secret"},
		map[string]any{"source": "-100123", "prefix": "/save"},
		map[string]any{"source": "-100123", "unknown": "x"},
		map[string]any{"source": "-100123", "enabled": 1},
	} {
		if _, err := ValidateRules([]any{bad}); err == nil {
			t.Fatalf("invalid row accepted: %v", bad)
		}
	}
	if _, err := ValidateRules([]any{}); err != nil {
		t.Fatal(err)
	}
}

type fakeTGClient struct {
	dialogs []TGDialog
	users   map[int64]bool
	sent    []string
	photos  int
	rs      *RuleState
}

func (f *fakeTGClient) GetDialogs(ctx context.Context) ([]TGDialog, error) { return f.dialogs, nil }
func (f *fakeTGClient) ResolveInputUser(ctx context.Context, id int64) (bool, error) {
	return f.users[id], nil
}
func (f *fakeTGClient) SendText(ctx context.Context, target int64, text string, spoiler bool) error {
	f.sent = append(f.sent, text)
	return nil
}
func (f *fakeTGClient) SendPhoto(ctx context.Context, target int64, photo *TGPhoto, caption string, spoiler bool) error {
	f.photos++
	f.sent = append(f.sent, caption)
	return nil
}
func (f *fakeTGClient) RuleState() *RuleState { return f.rs }

func TestDispatchRulesBasicAndFilters(t *testing.T) {
	f := &fakeTGClient{dialogs: []TGDialog{{ID: -100123, Name: "测试", Username: "sourceone"}}, users: map[int64]bool{7: true}, rs: newRuleState()}
	var reports []string
	submits := 0
	submit := func(text string) (int, error) { submits++; return 1, nil }
	report := func(ok bool, m string) { reports = append(reports, m) }
	row := Rule{Name: "r", Enabled: true, Source: "-100123", Direct: true}
	DispatchRules(context.Background(), f, []*TGMessage{{ID: 1, ChatID: -100123, Text: "电影 https://115.com/s/abc"}}, []Rule{row}, submit, report, "")
	if submits != 1 || len(reports) != 1 || !strings.Contains(reports[0], "已提交 1 条链接") {
		t.Fatalf("submits=%d reports=%v", submits, reports)
	}
	// include filter that does not match -> no action
	row2 := Rule{Name: "r2", Enabled: true, Source: "-100123", Direct: true, Include: "预告"}
	DispatchRules(context.Background(), f, []*TGMessage{{ID: 2, ChatID: -100123, Text: "电影"}}, []Rule{row2}, submit, report, "")
	if submits != 1 {
		t.Fatalf("filter not applied: %d", submits)
	}
	// bot target default: target empty, direct false -> use botID
	row3 := Rule{Name: "r3", Enabled: true, Source: "-100123", Direct: false}
	DispatchRules(context.Background(), f, []*TGMessage{{ID: 3, ChatID: -100123, Text: "电影"}}, []Rule{row3}, submit, report, "7")
	if len(f.sent) != 1 {
		t.Fatalf("bot target send missing: %v", f.sent)
	}
}
