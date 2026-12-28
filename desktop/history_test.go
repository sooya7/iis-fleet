package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

func seedSyntheticMessages(t *testing.T, a *App, count int) []Entry {
	t.Helper()
	out := make([]Entry, 0, count)
	for i := 1; i <= count; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		var text string
		switch {
		case i == 5:
			text = "第0005条早期记录：星舰巡检报告 Alpha-Early-Needle 验证早期跳转"
		case i == 600:
			text = "第0600条中部记录：巡检报告 middle-beta-check 中间位置"
		case i == count-1:
			text = fmt.Sprintf("第%04d条近期记录：ALPHA-RECENT-TAIL 接近底部", i)
		case i%17 == 0:
			text = fmt.Sprintf("第%04d条巡检报告：检查节点 Alpha 状态正常", i)
		case i%23 == 0:
			text = strings.Repeat("前导上下文填充内容。", 30) + fmt.Sprintf("【第%04d条超长命中关键词：星云部署】", i) + strings.Repeat("后续说明文字。", 30)
		default:
			text = fmt.Sprintf("合成消息 #%04d 普通对话内容 synthetic-msg-%04d", i, i)
		}
		m, err := a.entry("messages", role, text)
		if err != nil {
			t.Fatalf("seed message %d: %v", i, err)
		}
		out = append(out, m)
	}
	return out
}

func TestHistoryPaginationNoDuplicatesOrGaps(t *testing.T) {
	a := testApp(t)
	const total = 1205
	seeded := seedSyntheticMessages(t, a, total)

	// 1. state() returns bounded latest 120 messages and hasOlderMessages=true.
	st := a.state()
	latestRows, ok := st["messages"].([]Entry)
	if !ok {
		t.Fatalf("unexpected messages type: %T", st["messages"])
	}
	if len(latestRows) != 120 {
		t.Fatalf("expected 120 latest messages, got %d", len(latestRows))
	}
	if hasOlder, _ := st["hasOlderMessages"].(bool); !hasOlder {
		t.Fatal("expected hasOlderMessages=true for 1205 messages")
	}
	if latestRows[0].ID != seeded[total-120].ID || latestRows[119].ID != seeded[total-1].ID {
		t.Fatalf("latest range mismatch: got %s..%s, want %s..%s", latestRows[0].ID, latestRows[119].ID, seeded[total-120].ID, seeded[total-1].ID)
	}

	// 2. Empty query paginates through all 1205 messages in reverse order with zero duplicates or gaps.
	seen := map[string]bool{}
	collected := make([]string, 0, total)
	cursor := ""
	pages := 0
	for {
		page := a.searchHistory("", cursor, 40)
		pages++
		if len(page.Items) > 40 {
			t.Fatalf("page %d exceeded limit: %d", pages, len(page.Items))
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatalf("duplicate ID %s on page %d", item.ID, pages)
			}
			seen[item.ID] = true
			collected = append(collected, item.ID)
		}
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("expected empty nextCursor when hasMore=false, got %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatalf("expected non-empty nextCursor when hasMore=true on page %d", pages)
		}
		cursor = page.NextCursor
	}
	if len(collected) != total {
		t.Fatalf("expected %d paginated items, got %d", total, len(collected))
	}
	for i := 0; i < total; i++ {
		wantID := seeded[total-1-i].ID
		if collected[i] != wantID {
			t.Fatalf("order mismatch at index %d: got %s, want %s", i, collected[i], wantID)
		}
	}

	// 3. Chinese single-char, Chinese multi-char, English case-insensitive, and repeated queries.
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"single-han", "星"},
		{"multi-han", "巡检报告"},
		{"english-case-insensitive", "alpha"},
		{"english-upper-repeat", "ALPHA"},
		{"repeat-multi-han", "巡检报告"},
	} {
		wantIDs := []string{}
		qLower := strings.ToLower(tc.query)
		for i := len(seeded) - 1; i >= 0; i-- {
			if strings.Contains(strings.ToLower(seeded[i].Text), qLower) {
				wantIDs = append(wantIDs, seeded[i].ID)
			}
		}
		if len(wantIDs) == 0 {
			t.Fatalf("%s: expected non-zero matches", tc.name)
		}
		gotIDs := []string{}
		cur := ""
		for {
			page := a.searchHistory(tc.query, cur, 15)
			if len(page.Items) > 15 {
				t.Fatalf("%s: page exceeded limit: %d", tc.name, len(page.Items))
			}
			for _, item := range page.Items {
				gotIDs = append(gotIDs, item.ID)
				if utf8.RuneCountInString(item.Text) > historySnippetRunes+2 {
					t.Fatalf("%s: snippet too long (%d runes)", tc.name, utf8.RuneCountInString(item.Text))
				}
				if !strings.Contains(strings.ToLower(item.Text), qLower) {
					t.Fatalf("%s: snippet missing query %q: %q", tc.name, tc.query, item.Text)
				}
			}
			if !page.HasMore {
				break
			}
			cur = page.NextCursor
		}
		if len(gotIDs) != len(wantIDs) {
			t.Fatalf("%s: got %d matches, want %d", tc.name, len(gotIDs), len(wantIDs))
		}
		for i := range wantIDs {
			if gotIDs[i] != wantIDs[i] {
				t.Fatalf("%s: match %d got %s, want %s", tc.name, i, gotIDs[i], wantIDs[i])
			}
		}
	}
}

func TestHistoryPaginationStableUnderInsertAndDelete(t *testing.T) {
	a := testApp(t)
	seeded := seedSyntheticMessages(t, a, 120)

	// Fetch page 1 (newest 40: #120..#81).
	p1 := a.searchHistory("", "", 40)
	if len(p1.Items) != 40 || !p1.HasMore {
		t.Fatalf("unexpected page 1: len=%d hasMore=%v", len(p1.Items), p1.HasMore)
	}
	if p1.Items[0].ID != seeded[119].ID || p1.Items[39].ID != seeded[80].ID {
		t.Fatalf("unexpected page 1 bounds: %s..%s", p1.Items[0].ID, p1.Items[39].ID)
	}

	// Append 3 brand-new messages while user is paginating, AND delete the cursor item (#81) itself.
	for i := 0; i < 3; i++ {
		if _, err := a.entry("messages", "user", fmt.Sprintf("并发新消息 %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.del("messages", p1.NextCursor); err != nil {
		t.Fatal(err)
	}

	// Fetch page 2 using p1.NextCursor -> must start at #80 (seeded[79]) with no duplicates or skips.
	p2 := a.searchHistory("", p1.NextCursor, 40)
	if len(p2.Items) != 40 || !p2.HasMore {
		t.Fatalf("unexpected page 2: len=%d hasMore=%v", len(p2.Items), p2.HasMore)
	}
	if p2.Items[0].ID != seeded[79].ID || p2.Items[39].ID != seeded[40].ID {
		t.Fatalf("unexpected page 2 bounds after concurrent insert+delete: got %s..%s, want %s..%s",
			p2.Items[0].ID, p2.Items[39].ID, seeded[79].ID, seeded[40].ID)
	}
}

func TestMessageWindowAroundOlderNewerAndDeleted(t *testing.T) {
	dir := t.TempDir()
	a, err := openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	const total = 1200
	seeded := seedSyntheticMessages(t, a, total)

	// 1. Around early message #5 (index 4): expect #1..#35 (35 items), hasOlder=false, hasNewer=true.
	early, err := a.messageWindow("around", seeded[4].ID, "", 30, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !early.Found || early.HasOlder || !early.HasNewer {
		t.Fatalf("unexpected early flags: found=%v hasOlder=%v hasNewer=%v", early.Found, early.HasOlder, early.HasNewer)
	}
	if len(early.Messages) != 35 {
		t.Fatalf("expected 35 messages around #5, got %d", len(early.Messages))
	}
	if early.Messages[0].ID != seeded[0].ID || early.Messages[4].ID != seeded[4].ID || early.Messages[34].ID != seeded[34].ID {
		t.Fatalf("early window bounds mismatch: %s .. %s", early.Messages[0].ID, early.Messages[len(early.Messages)-1].ID)
	}

	// 2. Step newer from early window's last message (#35 -> #36..#75).
	nextSeg, err := a.messageWindow("newer", "", early.Messages[len(early.Messages)-1].ID, 0, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(nextSeg.Messages) != 40 || !nextSeg.HasOlder || !nextSeg.HasNewer {
		t.Fatalf("unexpected newer segment: len=%d hasOlder=%v hasNewer=%v", len(nextSeg.Messages), nextSeg.HasOlder, nextSeg.HasNewer)
	}
	if nextSeg.Messages[0].ID != seeded[35].ID || nextSeg.Messages[39].ID != seeded[74].ID {
		t.Fatalf("newer segment bounds mismatch: %s..%s", nextSeg.Messages[0].ID, nextSeg.Messages[39].ID)
	}

	// 3. Around middle message #600 (index 599): expect 61 items (#570..#630), hasOlder=true, hasNewer=true.
	mid, err := a.messageWindow("around", seeded[599].ID, "", 30, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !mid.Found || !mid.HasOlder || !mid.HasNewer || len(mid.Messages) != 61 {
		t.Fatalf("unexpected mid window: found=%v older=%v newer=%v len=%d", mid.Found, mid.HasOlder, mid.HasNewer, len(mid.Messages))
	}
	if mid.Messages[0].ID != seeded[569].ID || mid.Messages[30].ID != seeded[599].ID || mid.Messages[60].ID != seeded[629].ID {
		t.Fatalf("mid window bounds mismatch")
	}

	// 4. Step older from middle window's first message (#570 -> #530..#569).
	prevSeg, err := a.messageWindow("older", "", mid.Messages[0].ID, 0, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(prevSeg.Messages) != 40 || !prevSeg.HasOlder || !prevSeg.HasNewer {
		t.Fatalf("unexpected older segment: len=%d older=%v newer=%v", len(prevSeg.Messages), prevSeg.HasOlder, prevSeg.HasNewer)
	}
	if prevSeg.Messages[0].ID != seeded[529].ID || prevSeg.Messages[39].ID != seeded[568].ID {
		t.Fatalf("older segment bounds mismatch: %s..%s", prevSeg.Messages[0].ID, prevSeg.Messages[39].ID)
	}

	// 5. Around latest message #1200 (index 1199): expect 31 items, hasOlder=true, hasNewer=false.
	tail, err := a.messageWindow("around", seeded[total-1].ID, "", 30, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !tail.Found || !tail.HasOlder || tail.HasNewer || len(tail.Messages) != 31 {
		t.Fatalf("unexpected tail window: found=%v older=%v newer=%v len=%d", tail.Found, tail.HasOlder, tail.HasNewer, len(tail.Messages))
	}

	// 6. Deleted target returns Found=false and does not jump to another message.
	if err := a.del("messages", seeded[599].ID); err != nil {
		t.Fatal(err)
	}
	missing, err := a.messageWindow("around", seeded[599].ID, "", 30, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	if missing.Found || len(missing.Messages) != 0 {
		t.Fatalf("expected Found=false for deleted target, got found=%v len=%d", missing.Found, len(missing.Messages))
	}

	// 7. Export still exports all remaining 1199 messages.
	exportPathAny, err := a.api(context.Background(), "export", input{})
	if err != nil {
		t.Fatal(err)
	}
	exportPath, _ := exportPathAny.(string)
	rawExport, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Messages []Entry `json:"messages"`
	}
	if err := json.Unmarshal(rawExport, &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported.Messages) != total-1 {
		t.Fatalf("expected export to contain %d messages, got %d", total-1, len(exported.Messages))
	}

	// 8. Save draft, restart App, verify persistence and bounded HTTP API payloads.
	if err := a.save("config", "draft", "重启后保留的草稿"); err != nil {
		t.Fatal(err)
	}
	a.close()
	a, err = openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	a.host = "127.0.0.1:5657"
	h := a.handler()

	req := httptest.NewRequest("POST", "http://"+a.host+"/api/history", strings.NewReader(`{"Query":"Alpha-Early-Needle","Limit":40}`))
	req.Header.Set("X-Fleet", a.token)
	req.Header.Set("Origin", "http://"+a.host)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("history HTTP status %d: %s", rec.Code, rec.Body.String())
	}
	var page HistoryPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != seeded[4].ID {
		t.Fatalf("unexpected HTTP history result after restart: %+v", page)
	}

	req2 := httptest.NewRequest("POST", "http://"+a.host+"/api/messageWindow", strings.NewReader(fmt.Sprintf(`{"Mode":"around","ID":%q,"Before":30,"After":30}`, seeded[4].ID)))
	req2.Header.Set("X-Fleet", a.token)
	req2.Header.Set("Origin", "http://"+a.host)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("messageWindow HTTP status %d: %s", rec2.Code, rec2.Body.String())
	}
	var win MessageWindow
	if err := json.Unmarshal(rec2.Body.Bytes(), &win); err != nil {
		t.Fatal(err)
	}
	if !win.Found || len(win.Messages) != 35 || !win.HasNewer || win.HasOlder {
		t.Fatalf("unexpected HTTP messageWindow result after restart: found=%v len=%d older=%v newer=%v", win.Found, len(win.Messages), win.HasOlder, win.HasNewer)
	}

	var savedDraft string
	if !a.load("config", "draft", &savedDraft) || savedDraft != "重启后保留的草稿" {
		t.Fatalf("draft not preserved across restart: %q", savedDraft)
	}
}

func TestHelperSeedHistory(t *testing.T) {
	dir := os.Getenv("FLEET_SEED_DIR")
	if dir == "" {
		t.Skip("helper only; set FLEET_SEED_DIR to seed synthetic history")
	}
	a, err := openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	const total = 1200
	baseAt := now() - int64(total)*60_000
	err = a.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("messages"))
		for i := 1; i <= total; i++ {
			seq, err := b.NextSequence()
			if err != nil {
				return err
			}
			role := "user"
			if i%2 == 0 {
				role = "assistant"
			}
			var text string
			switch {
			case i == 5:
				text = "第0005条早期记录：星舰巡检报告 Alpha-Early-Needle 验证早期跳转"
			case i == 600:
				text = "第0600条中部记录：星舰巡检报告 middle-beta-check 中间位置"
			case i == total:
				text = "第1200条最新记录：最新收尾消息 ALPHA-LATEST-TAIL"
			case i%13 == 0:
				text = fmt.Sprintf("第%04d条巡检：星舰巡检报告 Alpha 节点状态正常", i)
			default:
				text = fmt.Sprintf("合成历史消息 #%04d 普通记录 synthetic-item-%04d", i, i)
			}
			m := Entry{
				ID:   fmt.Sprintf("%016d", seq),
				Role: role,
				Text: text,
				At:   baseAt + int64(i)*60_000,
			}
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			if err := b.Put([]byte(m.ID), raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

