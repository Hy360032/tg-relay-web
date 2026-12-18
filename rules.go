package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

// RuleError is a fixed, safe validation or delivery error for the management UI.
type RuleError struct{ Msg string }

func (e *RuleError) Error() string { return e.Msg }

func ruleErr(format string, a ...any) *RuleError { return &RuleError{Msg: fmt.Sprintf(format, a...)} }

// Rule is one personal-account forwarding rule. JSON names match the web UI.
type Rule struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
	Target  string `json:"target"`
	Include string `json:"include"`
	Exclude string `json:"exclude"`
	Prefix  string `json:"prefix"`
	Spoiler bool   `json:"spoiler"`
	Direct  bool   `json:"direct"`
}

var ruleFields = map[string]bool{
	"name": true, "enabled": true, "source": true, "target": true, "include": true,
	"exclude": true, "prefix": true, "spoiler": true, "direct": true,
}

var ruleUsername = regexp2.MustCompile(`^(?:@|(?:https?://)?t\.me/)([a-z][a-z0-9_]{0,31})/?$`, regexp2.IgnoreCase|regexp2.RE2)
var ruleNumber = regexp2.MustCompile(`^-?[1-9][0-9]{0,18}$`, regexp2.RE2)
var ruleTargetNumber = regexp2.MustCompile(`^[1-9][0-9]{0,18}$`, regexp2.RE2)

const maxRuleID = int64(1<<63 - 1)

func matchOK(re *regexp2.Regexp, s string) bool {
	m, err := re.FindStringMatch(s)
	return err == nil && m != nil
}

func pyLen(s string) int { return utf8.RuneCountInString(s) }

func hasBadRuleChars(s string) bool {
	for _, r := range s {
		if r < 32 || (r >= 0xD800 && r <= 0xDFFF) {
			return true
		}
	}
	return false
}

func normalizeRule(row any, index int) (Rule, error) {
	m, ok := row.(map[string]any)
	if !ok {
		return Rule{}, ruleErr("规则格式或字段错误")
	}
	for k := range m {
		if !ruleFields[k] {
			return Rule{}, ruleErr("规则格式或字段错误")
		}
	}
	rule := Rule{Name: "", Enabled: true, Source: "", Target: "", Include: "", Exclude: "", Prefix: "", Spoiler: false, Direct: false}
	_, hasDirect := m["direct"]
	if val, exists := m["name"]; exists {
		if v, ok := val.(string); ok {
			rule.Name = v
		} else {
			return Rule{}, ruleErr("字段类型不正确，频道和私聊 ID 请用字符串")
		}
	}
	if val, exists := m["enabled"]; exists {
		if v, ok := val.(bool); ok {
			rule.Enabled = v
		} else {
			return Rule{}, ruleErr("字段类型不正确，频道和私聊 ID 请用字符串")
		}
	}
	for _, f := range []string{"source", "target", "include", "exclude", "prefix"} {
		v, exists := m[f]
		if !exists {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return Rule{}, ruleErr("字段类型不正确，频道和私聊 ID 请用字符串")
		}
		if pyLen(s) > 512 || hasBadRuleChars(s) {
			return Rule{}, ruleErr("字段过长或含有无效字符")
		}
		switch f {
		case "source":
			rule.Source = strings.TrimSpace(s)
		case "target":
			rule.Target = strings.TrimSpace(s)
		case "include":
			rule.Include = strings.TrimSpace(s)
		case "exclude":
			rule.Exclude = strings.TrimSpace(s)
		case "prefix":
			rule.Prefix = strings.TrimSpace(s)
		}
	}
	if val, exists := m["spoiler"]; exists {
		if v, ok := val.(bool); ok {
			rule.Spoiler = v
		} else {
			return Rule{}, ruleErr("字段类型不正确，频道和私聊 ID 请用字符串")
		}
	}
	if hasDirect {
		v, ok := m["direct"].(bool)
		if !ok {
			return Rule{}, ruleErr("字段类型不正确，频道和私聊 ID 请用字符串")
		}
		rule.Direct = v
	}
	if rule.Name == "" {
		rule.Name = fmt.Sprintf("规则 %d", index)
	}
	if pyLen(rule.Name) > 80 || pyLen(rule.Prefix) > 128 {
		return Rule{}, ruleErr("名称最多 80 字，命令头最多 128 字")
	}
	source := rule.Source
	if m, merr := ruleUsername.FindStringMatch(source); merr == nil && m != nil && m.String() == source {
		g := m.GroupByNumber(1)
		rule.Source = "@" + strings.ToLower(g.String())
	} else if !matchOK(ruleNumber, source) || absIDTooBig(source) {
		return Rule{}, ruleErr("来源请填会话数字 ID、@用户名或 t.me/用户名")
	}
	target := rule.Target
	if !hasDirect {
		rule.Direct = target == ""
	}
	if rule.Direct && target != "" {
		return Rule{}, ruleErr("直接交给 115 时请清空私聊目标")
	}
	if rule.Prefix != "" && target == "" {
		return Rule{}, ruleErr("使用命令头必须填写目标私聊 ID")
	}
	if target != "" && (!matchOK(ruleTargetNumber, target) || absIDTooBig(target)) {
		return Rule{}, ruleErr("目标仅允许正数私聊 ID，留空发给自己的 Bot")
	}
	if rule.Source == rule.Target {
		return Rule{}, ruleErr("来源和转发目标不能相同")
	}
	for _, pair := range [][2]string{{rule.Include, "白名单"}, {rule.Exclude, "黑名单"}} {
		if pair[0] != "" {
			if _, err := getRulePattern(pair[0]); err != nil {
				return Rule{}, ruleErr("%s正则表达式无效", pair[1])
			}
		}
	}
	return rule, nil
}

func absIDTooBig(s string) bool {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return true
	}
	if v < 0 {
		v = -v
		if v < 0 {
			return true
		}
	}
	return v > maxRuleID
}

// ValidateRules accepts the JSON-decoded shape ([]any of map[string]any).
func ValidateRules(rows any) ([]Rule, error) {
	items, ok := rows.([]any)
	if !ok {
		if r, ok2 := rows.([]Rule); ok2 {
			items = make([]any, 0, len(r))
			for _, x := range r {
				b, _ := json.Marshal(x)
				var v any
				_ = json.Unmarshal(b, &v)
				items = append(items, v)
			}
		} else {
			return nil, ruleErr("转发规则应为列表，最多 100 条")
		}
	}
	if len(items) > 100 {
		return nil, ruleErr("转发规则应为列表，最多 100 条")
	}
	result := make([]Rule, 0, len(items))
	for i, row := range items {
		rule, err := normalizeRule(row, i+1)
		if err != nil {
			if re, ok := err.(*RuleError); ok {
				return nil, ruleErr("规则 %d：%s", i+1, re.Msg)
			}
			return nil, err
		}
		result = append(result, rule)
	}
	if err := checkCycles(result, nil); err != nil {
		return nil, err
	}
	return result, nil
}

func checkCycles(rows []Rule, aliases map[string]string) error {
	graph := map[string][]string{}
	for _, row := range rows {
		if row.Enabled && row.Target != "" {
			key := row.Source
			if a, ok := aliases[row.Source]; ok {
				key = a
			}
			graph[key] = append(graph[key], row.Target)
		}
	}
	visited := map[string]bool{}
	active := map[string]bool{}
	var visit func(string) error
	visit = func(source string) error {
		if active[source] {
			return ruleErr("转发规则存在回环，请检查来源与目标")
		}
		if !visited[source] {
			active[source] = true
			for _, target := range graph[source] {
				if err := visit(target); err != nil {
					return err
				}
			}
			delete(active, source)
			visited[source] = true
		}
		return nil
	}
	for source := range graph {
		if err := visit(source); err != nil {
			return err
		}
	}
	return nil
}

var rulePatternCache sync.Map // string -> *regexp2.Regexp

func getRulePattern(value string) (*regexp2.Regexp, error) {
	if hit, ok := rulePatternCache.Load(value); ok {
		return hit.(*regexp2.Regexp), nil
	}
	re, err := regexp2.Compile(value, regexp2.IgnoreCase)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = 25 * time.Millisecond
	rulePatternCache.Store(value, re)
	return re, nil
}

// RuleState caches dialogs/aliases for 60 seconds and deduplicates deliveries.
type RuleState struct {
	mu      sync.Mutex
	expiry  time.Time
	dialogs map[int64]TGDialog
	aliases map[string]string
	seen    map[string]struct{}
	order   []string
}

func newRuleState() *RuleState {
	return &RuleState{dialogs: map[int64]TGDialog{}, aliases: map[string]string{}, seen: map[string]struct{}{}}
}

func (s *RuleState) refresh(ctx context.Context, client TGClient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.expiry) {
		return nil
	}
	list, err := client.GetDialogs(ctx)
	if err != nil {
		return err
	}
	s.applyLocked(list)
	return nil
}

func (s *RuleState) applyLocked(list []TGDialog) {
	aliases := map[string]string{}
	dialogs := map[int64]TGDialog{}
	for _, dlg := range list {
		if dlg.Unavailable || dlg.Left || dlg.Deactivated || dlg.Deleted || dlg.Kicked {
			continue
		}
		dialogs[dlg.ID] = dlg
		names := []string{}
		if dlg.Username != "" {
			names = append(names, dlg.Username)
		}
		names = append(names, dlg.Usernames...)
		for _, n := range names {
			if n != "" {
				aliases["@"+strings.ToLower(n)] = strconv.FormatInt(dlg.ID, 10)
			}
		}
	}
	s.aliases, s.dialogs = aliases, dialogs
	s.expiry = time.Now().Add(60 * time.Second)
}

// AdoptDialogs seeds the rule cache from the dialog list fetched at login.
func (s *RuleState) AdoptDialogs(list []TGDialog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyLocked(list)
}

func (s *RuleState) claim(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[key]; ok {
		return false
	}
	s.seen[key] = struct{}{}
	s.order = append(s.order, key)
	if len(s.order) > 4096 {
		delete(s.seen, s.order[0])
		s.order = s.order[1:]
	}
	return true
}

func messageText(m *TGMessage) string { return strings.TrimSpace(m.Text) }

func utf16Units(s string) []uint16 { return utf16.Encode([]rune(s)) }

func utf16Len(s string) int { return len(utf16Units(s)) }

func expandedMessage(m *TGMessage) string {
	units := utf16Units(m.Text)
	type ins struct {
		pos int
		url string
	}
	hidden := make([]ins, 0, len(m.Entities))
	for _, e := range m.Entities {
		if e.Type == "text_url" && e.URL != "" {
			pos := e.Offset
			if pos < 0 {
				pos = 0
			}
			if pos > len(units) {
				pos = len(units)
			}
			hidden = append(hidden, ins{pos, e.URL})
		}
	}
	sort.SliceStable(hidden, func(i, j int) bool { return hidden[i].pos > hidden[j].pos })
	for _, h := range hidden {
		u := utf16Units(" " + h.url + " ")
		units = append(units[:h.pos], append(u, units[h.pos:]...)...)
	}
	text := strings.TrimSpace(string(utf16.Decode(units)))
	links := []string{}
	for _, u := range m.Buttons {
		if u == "" {
			continue
		}
		seen := false
		for _, prev := range links {
			if prev == u {
				seen = true
			}
		}
		if !seen {
			links = append(links, u)
		}
	}
	parts := append([]string{text}, links...)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func ruleAccept(row Rule, text string) (bool, error) {
	if row.Exclude != "" {
		re, err := getRulePattern(row.Exclude)
		if err != nil {
			return false, ruleErr("正则匹配异常，已跳过该规则")
		}
		ok, err := re.MatchString(text)
		if err != nil {
			if strings.Contains(err.Error(), "timeout") {
				return false, ruleErr("正则匹配超时，已跳过该规则")
			}
			return false, ruleErr("正则匹配异常，已跳过该规则")
		}
		if ok {
			return false, nil
		}
	}
	if row.Include != "" {
		re, err := getRulePattern(row.Include)
		if err != nil {
			return false, ruleErr("正则匹配异常，已跳过该规则")
		}
		ok, err := re.MatchString(text)
		if err != nil {
			if strings.Contains(err.Error(), "timeout") {
				return false, ruleErr("正则匹配超时，已跳过该规则")
			}
			return false, ruleErr("正则匹配异常，已跳过该规则")
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func deliverRule(ctx context.Context, client TGClient, row Rule, message *TGMessage, text string) (bool, error) {
	if row.Prefix != "" {
		if text == "" {
			return false, nil
		}
		text = row.Prefix + " " + text
	}
	photo := message.Photo
	if row.Prefix != "" {
		photo = nil
	}
	spoiler := row.Spoiler || message.MediaSpoiler
	if text == "" && photo == nil {
		return false, nil
	}
	limit := 4096
	if photo != nil {
		limit = 1024
	}
	if utf16Len(text) > limit {
		return false, ruleErr("文字超过 Telegram 单条发送限制，未转发")
	}
	valid, err := client.ResolveInputUser(ctx, mustAtoi(row.Target))
	if err != nil || !valid {
		return false, ruleErr("目标不是可用的私聊")
	}
	if photo != nil {
		if err := client.SendPhoto(ctx, mustAtoi(row.Target), photo, text, spoiler); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := client.SendText(ctx, mustAtoi(row.Target), text, spoiler && row.Prefix == ""); err != nil {
		return false, err
	}
	return true, nil
}

func mustAtoi(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

// DispatchRules handles one message or one album, using a single captioned
// item per album. It mirrors tgrules.dispatch.
func DispatchRules(ctx context.Context, client TGClient, messages []*TGMessage, rows []Rule, submit func(string) (int, error), report func(bool, string), botID string) {
	if len(messages) == 0 || len(rows) == 0 {
		return
	}
	sort.SliceStable(messages, func(i, j int) bool { return messages[i].ID < messages[j].ID })
	first := messages[0]
	src := first.ChatID
	if src == 0 {
		return
	}
	for _, m := range messages {
		if m.ChatID != src || m.Out || m.Action {
			return
		}
	}
	validated, err := ValidateRules(rows)
	if err != nil {
		report(false, err.Error())
		return
	}
	rows = validated
	if botID != "" {
		for i := range rows {
			if !rows[i].Direct && rows[i].Target == "" {
				rows[i].Target = botID
			}
		}
	}
	srcStr := strconv.FormatInt(src, 10)
	relevant := false
	for _, r := range rows {
		if r.Enabled && (r.Source == srcStr || strings.HasPrefix(r.Source, "@")) {
			relevant = true
			break
		}
	}
	if !relevant {
		return
	}
	state := client.RuleState()
	if state == nil {
		state = newRuleState()
	}
	if err := state.refresh(ctx, client); err != nil {
		report(false, "无法核对 Telegram 会话，请检查登录状态")
		return
	}
	state.mu.Lock()
	entity, found := state.dialogs[src]
	aliases := state.aliases
	state.mu.Unlock()
	if !found || entity.Unavailable || entity.Left || entity.Deactivated || entity.Deleted || entity.Kicked {
		return
	}
	if err := checkCycles(rows, aliases); err != nil {
		report(false, err.Error())
		return
	}
	var message *TGMessage
	if first.GroupedID != 0 || len(messages) > 1 {
		for _, m := range messages {
			if messageText(m) != "" {
				message = m
				break
			}
		}
	} else {
		message = first
	}
	protected := entity.NoForwards
	for _, m := range messages {
		if m.NoForwards {
			protected = true
		}
	}
	if message == nil {
		return
	}
	text := expandedMessage(message)
	for i, row := range rows {
		if !row.Enabled {
			continue
		}
		alias := row.Source
		if a, ok := aliases[row.Source]; ok {
			alias = a
		}
		if alias != srcStr {
			continue
		}
		label := fmt.Sprintf("规则 %d：", i+1)
		accepted, aerr := ruleAccept(row, text)
		if aerr != nil {
			report(false, label+aerr.Error())
			continue
		}
		if !accepted {
			continue
		}
		target := row.Target
		if !row.Direct && target == "" {
			report(false, label+"请连接自己的 Bot 并确认个人账号 ID 与 Bot 用户 ID 一致")
			continue
		}
		kind := "single"
		groupKey := int64(first.ID)
		if first.GroupedID != 0 {
			kind = "album"
			groupKey = first.GroupedID
		}
		key := fmt.Sprintf("%d|%s|%d|%s", src, kind, groupKey, target)
		if !state.claim(key) {
			continue
		}
		if protected {
			report(false, label+"来源限制转发，已跳过")
			continue
		}
		if target != "" {
			ok, derr := deliverRule(ctx, client, row, message, text)
			if derr != nil {
				report(false, label+derr.Error())
				continue
			}
			if ok {
				report(true, label+"已转发到私聊")
			}
		} else if text != "" {
			count, serr := submit(text)
			if serr != nil {
				report(false, label+"本机 115 提交失败")
				continue
			}
			if count > 0 {
				report(true, label+fmt.Sprintf("已提交 %d 条链接", count))
			}
		}
	}
}

// TestTarget sends a real test message to a private target, or validates a
// local-direct rule without writing anything.
func TestTarget(ctx context.Context, client TGClient, row any) (string, error) {
	validated, err := ValidateRules([]any{row})
	if err != nil {
		return "", err
	}
	rule := validated[0]
	if rule.Target == "" {
		if !rule.Direct {
			return "", ruleErr("请先连接自己的 Bot")
		}
		return "本机 115 配置检查通过，未提交任务", nil
	}
	valid, rerr := client.ResolveInputUser(ctx, mustAtoi(rule.Target))
	if rerr != nil || !valid {
		return "", ruleErr("测试发送失败，请检查账号登录、私聊 ID 和发送权限")
	}
	if err := client.SendText(ctx, mustAtoi(rule.Target), "云递 · 这是一条转发目标测试消息。", false); err != nil {
		return "", ruleErr("测试发送失败，请检查账号登录、私聊 ID 和发送权限")
	}
	return "测试消息已发送到目标私聊", nil
}

// helper for printable check used elsewhere (username validation etc.)
func isPrintableRune(r rune) bool { return unicode.IsPrint(r) }
