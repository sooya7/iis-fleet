package main

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

const (
	defaultLatestLimit    = 120
	maxLatestLimit        = 120
	defaultHistoryLimit   = 40
	maxHistoryLimit       = 60
	defaultWindowSide     = 30
	maxWindowSide         = 40
	defaultWindowStepSize = 40
	maxWindowStepSize     = 60
	historySnippetRunes   = 220
)

type HistoryItem struct {
	ID    string `json:"ID"`
	Role  string `json:"Role"`
	Text  string `json:"Text"`
	Model string `json:"Model,omitempty"`
	State string `json:"State,omitempty"`
	At    int64  `json:"At"`
}

type HistoryPage struct {
	Items      []HistoryItem `json:"items"`
	NextCursor string        `json:"nextCursor"`
	HasMore    bool          `json:"hasMore"`
	Query      string        `json:"query"`
}

type MessageWindow struct {
	Messages []Entry `json:"messages"`
	Found    bool    `json:"found"`
	HasOlder bool    `json:"hasOlder"`
	HasNewer bool    `json:"hasNewer"`
	TargetID string  `json:"targetId,omitempty"`
	Mode     string  `json:"mode"`
}

func clampHistoryInt(v, def, minVal, maxVal int) int {
	if v <= 0 {
		v = def
	}
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func reverseEntries(rows []Entry) {
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
}

func decodeEntry(v []byte) (Entry, bool) {
	var m Entry
	if len(v) == 0 || json.Unmarshal(v, &m) != nil {
		return Entry{}, false
	}
	return m, true
}

func makeHistorySnippet(text, query string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	if query == "" {
		return string(runes[:maxRunes]) + "…"
	}
	lowerText := strings.ToLower(text)
	lowerQuery := strings.ToLower(query)
	idx := strings.Index(lowerText, lowerQuery)
	if idx < 0 {
		return string(runes[:maxRunes]) + "…"
	}
	matchRune := utf8.RuneCountInString(lowerText[:idx])
	if matchRune >= len(runes) {
		matchRune = len(runes) - 1
	}
	qRunes := utf8.RuneCountInString(query)
	start := matchRune - maxRunes/3
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}
	// Ensure the beginning of the match is inside the slice.
	if matchRune < start {
		start = matchRune
		end = start + maxRunes
		if end > len(runes) {
			end = len(runes)
		}
	} else if qRunes > 0 && matchRune+qRunes > end && matchRune-start > 20 {
		start = matchRune - 20
		if start < 0 {
			start = 0
		}
		end = start + maxRunes
		if end > len(runes) {
			end = len(runes)
		}
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(string(runes[start:end]))
	if end < len(runes) {
		b.WriteString("…")
	}
	return b.String()
}

// latestMessages returns up to limit most recent messages in chronological order
// and whether at least one older message exists in the messages bucket.
func (a *App) latestMessages(limit int) ([]Entry, bool) {
	limit = clampHistoryInt(limit, defaultLatestLimit, 1, maxLatestLimit)
	rows := make([]Entry, 0, limit)
	hasOlder := false
	a.db.View(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("messages"))
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			m, ok := decodeEntry(v)
			if !ok {
				continue
			}
			if len(rows) >= limit {
				hasOlder = true
				break
			}
			rows = append(rows, m)
		}
		return nil
	})
	reverseEntries(rows)
	return rows, hasOlder
}

// searchHistory performs a local, bounded, reverse-chronological keyset-paginated
// search over the messages bucket.
func (a *App) searchHistory(query, cursor string, limit int) HistoryPage {
	limit = clampHistoryInt(limit, defaultHistoryLimit, 1, maxHistoryLimit)
	q := strings.TrimSpace(query)
	qLower := strings.ToLower(q)
	cursor = strings.TrimSpace(cursor)

	items := make([]HistoryItem, 0, limit)
	hasMore := false

	a.db.View(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("messages"))
		if b == nil {
			return nil
		}
		c := b.Cursor()
		var k, v []byte
		if cursor == "" {
			k, v = c.Last()
		} else {
			k, v = c.Seek([]byte(cursor))
			if k == nil {
				k, v = c.Last()
			} else {
				k, v = c.Prev()
			}
		}
		for ; k != nil; k, v = c.Prev() {
			m, ok := decodeEntry(v)
			if !ok {
				continue
			}
			if qLower != "" && !strings.Contains(strings.ToLower(m.Text), qLower) {
				continue
			}
			if len(items) >= limit {
				hasMore = true
				break
			}
			items = append(items, HistoryItem{
				ID:    m.ID,
				Role:  m.Role,
				Text:  makeHistorySnippet(m.Text, q, historySnippetRunes),
				Model: m.Model,
				State: m.State,
				At:    m.At,
			})
		}
		return nil
	})

	nextCursor := ""
	if hasMore && len(items) > 0 {
		nextCursor = items[len(items)-1].ID
	}
	return HistoryPage{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
		Query:      q,
	}
}

// messageWindow returns a bounded chronological slice of messages for:
// - mode "latest": up to defaultLatestLimit newest messages
// - mode "around": target message ID plus up to before/after context messages
// - mode "older": up to limit messages strictly older than cursor
// - mode "newer": up to limit messages strictly newer than cursor
func (a *App) messageWindow(mode, targetID, cursor string, before, after, limit int) (MessageWindow, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "latest"
	}
	switch mode {
	case "latest":
		rows, hasOlder := a.latestMessages(clampHistoryInt(limit, defaultLatestLimit, 1, maxLatestLimit))
		return MessageWindow{
			Messages: rows,
			Found:    true,
			HasOlder: hasOlder,
			HasNewer: false,
			Mode:     "latest",
		}, nil

	case "around":
		targetID = strings.TrimSpace(targetID)
		if targetID == "" {
			return MessageWindow{Messages: []Entry{}, Found: false, Mode: "around"}, nil
		}
		before = clampHistoryInt(before, defaultWindowSide, 1, maxWindowSide)
		after = clampHistoryInt(after, defaultWindowSide, 1, maxWindowSide)
		res := MessageWindow{Messages: []Entry{}, Mode: "around", TargetID: targetID}

		a.db.View(func(t *bolt.Tx) error {
			b := t.Bucket([]byte("messages"))
			if b == nil {
				return nil
			}
			c := b.Cursor()
			k, v := c.Seek([]byte(targetID))
			if k == nil || string(k) != targetID {
				return nil
			}
			target, ok := decodeEntry(v)
			if !ok {
				return nil
			}
			res.Found = true

			prevRows := make([]Entry, 0, before)
			for pk, pv := c.Prev(); pk != nil; pk, pv = c.Prev() {
				m, ok := decodeEntry(pv)
				if !ok {
					continue
				}
				if len(prevRows) >= before {
					res.HasOlder = true
					break
				}
				prevRows = append(prevRows, m)
			}
			reverseEntries(prevRows)

			c.Seek([]byte(targetID))
			nextRows := make([]Entry, 0, after)
			for nk, nv := c.Next(); nk != nil; nk, nv = c.Next() {
				m, ok := decodeEntry(nv)
				if !ok {
					continue
				}
				if len(nextRows) >= after {
					res.HasNewer = true
					break
				}
				nextRows = append(nextRows, m)
			}

			out := make([]Entry, 0, len(prevRows)+1+len(nextRows))
			out = append(out, prevRows...)
			out = append(out, target)
			out = append(out, nextRows...)
			res.Messages = out
			return nil
		})
		return res, nil

	case "older":
		cursor = strings.TrimSpace(cursor)
		if cursor == "" {
			return MessageWindow{}, errors.New("缺少分页游标")
		}
		limit = clampHistoryInt(limit, defaultWindowStepSize, 1, maxWindowStepSize)
		res := MessageWindow{Messages: []Entry{}, Found: true, Mode: "older"}

		a.db.View(func(t *bolt.Tx) error {
			b := t.Bucket([]byte("messages"))
			if b == nil {
				return nil
			}
			c := b.Cursor()
			k, v := c.Seek([]byte(cursor))
			if k == nil {
				k, v = c.Last()
			} else {
				k, v = c.Prev()
			}
			rows := make([]Entry, 0, limit)
			for ; k != nil; k, v = c.Prev() {
				m, ok := decodeEntry(v)
				if !ok {
					continue
				}
				if len(rows) >= limit {
					res.HasOlder = true
					break
				}
				rows = append(rows, m)
			}
			reverseEntries(rows)
			res.Messages = rows

			// Check if any message exists newer than the newest item in this slice (or >= cursor).
			checkKey := []byte(cursor)
			if len(rows) > 0 {
				if nk, _ := c.Seek([]byte(rows[len(rows)-1].ID)); nk != nil {
					if nk2, _ := c.Next(); nk2 != nil {
						res.HasNewer = true
					}
				}
			} else if nk, _ := c.Seek(checkKey); nk != nil {
				res.HasNewer = true
			}
			return nil
		})
		return res, nil

	case "newer":
		cursor = strings.TrimSpace(cursor)
		if cursor == "" {
			return MessageWindow{}, errors.New("缺少分页游标")
		}
		limit = clampHistoryInt(limit, defaultWindowStepSize, 1, maxWindowStepSize)
		res := MessageWindow{Messages: []Entry{}, Found: true, Mode: "newer"}

		a.db.View(func(t *bolt.Tx) error {
			b := t.Bucket([]byte("messages"))
			if b == nil {
				return nil
			}
			c := b.Cursor()
			k, v := c.Seek([]byte(cursor))
			if k != nil && string(k) == cursor {
				k, v = c.Next()
			}
			rows := make([]Entry, 0, limit)
			for ; k != nil; k, v = c.Next() {
				m, ok := decodeEntry(v)
				if !ok {
					continue
				}
				if len(rows) >= limit {
					res.HasNewer = true
					break
				}
				rows = append(rows, m)
			}
			res.Messages = rows

			if len(rows) > 0 {
				if pk, _ := c.Seek([]byte(rows[0].ID)); pk != nil {
					if pk2, _ := c.Prev(); pk2 != nil {
						res.HasOlder = true
					}
				}
			} else if pk, _ := c.Seek([]byte(cursor)); pk != nil {
				if string(pk) == cursor {
					res.HasOlder = true
				} else if pk2, _ := c.Prev(); pk2 != nil {
					res.HasOlder = true
				}
			} else if lastK, _ := c.Last(); lastK != nil {
				res.HasOlder = true
			}
			return nil
		})
		return res, nil

	default:
		return MessageWindow{}, errors.New("未知的消息窗口模式")
	}
}
