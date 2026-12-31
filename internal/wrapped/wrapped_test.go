package wrapped

import (
	"bytes"
	"encoding/json"
	"image"
	"image/draw"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/cnu/claude-stats/internal/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	opus   = "claude-opus-5-5"
	sonnet = "claude-sonnet-5-5"
)

// msg returns an assistant message with a recorded cost, which the price list
// does not change.
func msg(uuid, apiID, session string, at time.Time, cost float64) db.UsageMessage {
	return db.UsageMessage{
		UUID: uuid, APIMessageID: apiID, SessionID: session, ProjectDir: "/home/me/Projects/app",
		Timestamp: at.UnixMilli(), Role: "assistant", Model: opus, Input: 100, Output: 10,
		Cost: cost, CostRecorded: true,
	}
}

func noUsage(m db.UsageMessage) db.UsageMessage {
	copyUsage(&m, db.UsageMessage{})
	return m
}

func utc(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
}

func build(opts Options, sources ...[]db.UsageMessage) *Report {
	opts.Year = 2026
	if opts.Location == nil {
		opts.Location = time.UTC
	}
	var in []Source
	for _, messages := range sources {
		in = append(in, Source{Name: "m", Messages: messages})
	}
	return Build(in, opts)
}

func TestBuild_YearLimitsUseTimezone(t *testing.T) {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, kolkata)
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, kolkata)

	r := build(Options{Location: kolkata}, []db.UsageMessage{
		msg("before", "a", "s1", start.Add(-time.Millisecond), 1),
		msg("first", "b", "s2", start, 2),
		msg("last", "c", "s3", end.Add(-time.Millisecond), 4),
		msg("after", "d", "s4", end, 8),
	})
	assert.InDelta(t, 6, r.Totals.CostUSD, 1e-9)
	assert.Equal(t, 2, r.Totals.Sessions)
	assert.Equal(t, "2026-01-01", r.Totals.FirstDay)
	assert.Equal(t, "2026-12-31", r.Totals.LastDay)
	assert.InDelta(t, 2, r.Months[0].CostUSD, 1e-9)
	assert.InDelta(t, 4, r.Months[11].CostUSD, 1e-9)
	assert.Equal(t, "Asia/Kolkata", r.Timezone)
}

func TestBuild_Records(t *testing.T) {
	r := build(Options{}, []db.UsageMessage{
		msg("1", "a", "short", utc(2, 27, 9, 0), 1),
		msg("2", "b", "short", utc(2, 28, 9, 0), 9),
		msg("3", "c", "long", utc(3, 1, 9, 0), 1),
		msg("4", "d", "long", utc(3, 1, 9, 10), 1),
		msg("5", "e", "long", utc(3, 1, 9, 20), 1),
		msg("6", "f", "long", utc(3, 5, 9, 0), 1), // the pause does not count
	})
	assert.Equal(t, 3, r.Records.StreakDays)
	assert.Equal(t, "2026-02-27", r.Records.StreakStart)
	assert.Equal(t, "2026-03-01", r.Records.StreakEnd)
	assert.Equal(t, "2026-02-28", r.Records.BusiestDay)
	assert.Equal(t, "long", r.Records.LongestSession)
	assert.Equal(t, (20 * time.Minute).Milliseconds(), r.Records.LongestActiveMs)
	assert.Equal(t, 4, r.Totals.ActiveDays)
	assert.Equal(t, 9, r.Pattern.PeakHour)
	assert.Equal(t, "Early bird", r.Pattern.Label)
}

func TestBuild_ModelsAndTools(t *testing.T) {
	dated := msg("1", "a", "s", utc(1, 5, 9, 0), 3)
	dated.Model = opus + "-20260901"
	dated.Tools = []string{"Bash", "Bash", "Read"}
	other := msg("3", "c", "s", utc(2, 5, 9, 0), 5)
	other.Model = sonnet
	synthetic := msg("4", "d", "s", utc(2, 5, 9, 0), 0)
	synthetic.Model = "<synthetic>"

	r := build(Options{}, []db.UsageMessage{dated, msg("2", "b", "s", utc(1, 5, 9, 1), 4), other, synthetic})
	assert.Equal(t, []Ranked{{opus, 2, 7}, {sonnet, 1, 5}}, r.Models)
	assert.Equal(t, []Ranked{{"Bash", 2, 0}, {"Read", 1, 0}}, r.Tools)
	assert.Equal(t, opus, r.Months[0].FavoriteModel)
	assert.Equal(t, sonnet, r.Months[1].FavoriteModel)
	assert.Empty(t, r.Months[2].FavoriteModel)
	assert.Equal(t, 3, r.Totals.Responses)
}

func TestBuild_CacheSavings(t *testing.T) {
	m := msg("1", "a", "s", utc(1, 5, 9, 0), 1)
	m.CacheRead, m.CacheCreate = 3_000_000, 1_000_000
	r := build(Options{}, []db.UsageMessage{m})
	assert.InDelta(t, 0.75, r.Cache.HitRatio, 1e-9)
	assert.InDelta(t, 3*(4-0.2)-1*(5-4), r.Cache.SavedUSD, 1e-9)
}

func TestBuild_MergeCountsSharedMessagesOnce(t *testing.T) {
	// One API message on two rows. Each machine kept the usage on a different
	// row, and the first machine lost the API ID of its row.
	a := msg("u1", "", "s", utc(4, 1, 9, 0), 1)
	b := msg("u2", "api", "s", utc(4, 1, 9, 1), 1)
	a.Tools = []string{"Bash"}
	withID := noUsage(a)
	withID.APIMessageID = "api"

	first := []db.UsageMessage{a, msg("only1", "x", "s1", utc(4, 2, 9, 0), 10)}
	second := []db.UsageMessage{withID, b, msg("only2", "y", "s2", utc(4, 3, 9, 0), 100)}

	for _, r := range []*Report{build(Options{}, first, second), build(Options{}, second, first)} {
		assert.InDelta(t, 111, r.Totals.CostUSD, 1e-9)
		assert.Equal(t, 3, r.Totals.Responses)
		assert.Equal(t, 3, r.Totals.Sessions)
		assert.Equal(t, 3, r.Records.StreakDays, "the streak uses both machines")
		assert.Equal(t, []Ranked{{"Bash", 1, 0}}, r.Tools)
		require.Len(t, r.Machines, 2)
		assert.Equal(t, 2, r.Machines[0].Sessions)
	}
}

func TestBuild_MergeDoesNotDependOnOrder(t *testing.T) {
	moved := func(session, dir string) []db.UsageMessage {
		list := []db.UsageMessage{
			msg("u1", "a", session, utc(4, 1, 9, 0), 1), msg("u2", "b", session, utc(4, 1, 9, 5), 1),
			msg("new-"+session, "c-"+session, session, utc(4, 1, 9, 10), 1),
		}
		for i := range list {
			list[i].ProjectDir = dir
		}
		return list
	}
	x, y := moved("s1", "/home/me/Projects/app"), moved("s2", "/home/me/Projects/other")
	first, second := build(Options{}, x, y), build(Options{}, y, x)
	assert.InDelta(t, 4, first.Totals.CostUSD, 1e-9)
	first.Machines, second.Machines = nil, nil
	assert.Equal(t, first, second)

	// The same session in different directories.
	x, y = moved("s1", "/home/me/Projects/app"), moved("s1", "/home/me/Projects/other")
	first, second = build(Options{}, x, y), build(Options{}, y, x)
	first.Machines, second.Machines = nil, nil
	assert.Equal(t, first, second)
}

func TestWriteImage(t *testing.T) {
	small := build(Options{}, []db.UsageMessage{msg("1", "a", "s", utc(1, 5, 9, 0), 1.5)})
	large := build(Options{}, []db.UsageMessage{msg("1", "a", "s", utc(1, 5, 13, 0), 1)})
	large.Totals.CostUSD, large.Totals.Sessions, large.Totals.CacheRead = 12_345_678, 1_234_567, 9_999_900_000_000
	large.Models[0].Name = "日本-" + strings.Repeat("long-model-name-", 10)
	for name, r := range map[string]*Report{"small": small, "large": large} {
		for _, landscape := range []bool{false, true} {
			var out bytes.Buffer
			require.NoError(t, WriteImage(&out, r, landscape), name)
			img, err := png.Decode(&out)
			require.NoError(t, err)
			want := image.Pt(1080, 1350)
			if landscape {
				want = image.Pt(1600, 900)
			}
			assert.Equal(t, want, img.Bounds().Size())

			// All content stays inside the margin. The dial can be up to 30 px wider.
			pixels := image.NewRGBA(img.Bounds())
			draw.Draw(pixels, pixels.Bounds(), img, image.Point{}, draw.Src)
			background := [4]byte(pixels.Pix[:4])
			drawn := 0
			for y := range want.Y {
				for x := range want.X {
					if i := pixels.PixOffset(x, y); [4]byte(pixels.Pix[i:i+4]) == background {
						continue
					}
					drawn++
					if x < 40 || x >= want.X-40 || y < 40 || y >= want.Y-40 {
						t.Fatalf("%s: pixel at %d,%d is outside the margin", name, x, y)
					}
				}
			}
			assert.Greater(t, drawn, 10_000)
		}
	}

	var out bytes.Buffer
	assert.ErrorIs(t, WriteImage(&out, build(Options{}, nil), false), ErrNoUsage)
	assert.Zero(t, out.Len())
}

func TestCanvasFit(t *testing.T) {
	c, err := newCanvas(10, 10, paletteFor(labelNight))
	require.NoError(t, err)
	s, size := c.fit(c.bold, 72, 300, strings.Repeat("wide ", 20))
	assert.EqualValues(t, minTextSize, size)
	assert.True(t, strings.HasSuffix(s, "…"))
	assert.LessOrEqual(t, c.measure(c.bold, size, s), 300.0)
	assert.Equal(t, "a?", drawable(c.bold, "a日"))
}

func TestModelTitle(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-5": "Opus 5.5", "claude-opus-5": "Opus 5", "claude-3-5-sonnet-20241022": "3.5 Sonnet",
		"claude-haiku-4-5-20251001": "Haiku 4.5", "gpt-x": "gpt-x", "claude-": "claude-",
	} {
		assert.Equal(t, want, modelTitle(id), id)
	}
}

func TestWriteText_LongProjectName(t *testing.T) {
	m := msg("1", "a", "s", utc(1, 5, 9, 0), 1)
	m.ProjectDir = "/srv/" + strings.Repeat("x", 90)
	var out bytes.Buffer
	require.NoError(t, WriteText(&out, build(Options{}, []db.UsageMessage{m}), false))
	assert.Contains(t, out.String(), "Longest session ")
	for _, line := range strings.Split(out.String(), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(line), cardWidth+4)
	}
}

func TestBuild_MergeKeepsMostCompleteUsage(t *testing.T) {
	partial := msg("u", "api", "s", utc(4, 1, 9, 0), 1)
	full := partial
	full.Output, full.Cost = 500, 2
	for _, r := range []*Report{
		build(Options{}, []db.UsageMessage{partial}, []db.UsageMessage{full}),
		build(Options{}, []db.UsageMessage{full}, []db.UsageMessage{partial}),
	} {
		assert.EqualValues(t, 500, r.Totals.OutputTokens)
		assert.InDelta(t, 2, r.Totals.CostUSD, 1e-9)
	}
}

func TestBuild_MergeUsesOnePriceList(t *testing.T) {
	stale := msg("u", "api", "s", utc(4, 1, 9, 0), 99)
	stale.Input, stale.Output, stale.CostRecorded = 1_000_000, 0, false
	r := build(Options{}, []db.UsageMessage{stale}, nil)
	assert.InDelta(t, 4, r.Totals.CostUSD, 1e-9)

	r = build(Options{}, []db.UsageMessage{stale})
	assert.InDelta(t, 99, r.Totals.CostUSD, 1e-9, "one machine agrees with its dashboard")
}

func TestProjectNames(t *testing.T) {
	tests := map[string]string{
		"/home/me/Projects/app":                        "Projects/app",
		"/Users/me/Projects/app":                       "Projects/app",
		"/home/me/Projects/app/.claude/worktrees/x-1":  "Projects/app",
		"/home/me/Projects/app/.claude/worktrees/x/ui": "Projects/app",
		"/home/me/Projects/app/.worktrees/x":           "Projects/app",
		"/home/me/.t3/worktrees/app/main":              "Projects/app",
		"/home/me/.t3/worktrees/gone/main":             "gone",
		"/home/me/Projects/worktrees":                  "Projects/worktrees",
		"/home/me/Projects/app/worktrees/x":            "Projects/app",
		"/home/me/Projects/app/worktrees/x/ui":         "Projects/app",
		"/home/me/Projects/worktrees/blog/x":           "blog",
		"/home/me/worktrees/app/feat":                  "Projects/app",
		"/home/me/worktrees/other/fix":                 "other",
		"/home/me/.worktrees/third/fix":                "third",
		"/home/me/.claude-worktrees/fourth/fox":        "fourth",
		"/home/me/.codex/worktrees/1a2b/fifth":         "fifth",
		"/home/me":                                     "~",
		"/Users/me/Work":                               "~/Work",
		"/tmp/x/y":                                     tempProject,
		"/run/user/1000/agent-1":                       tempProject,
		"/root/.worktrees/sixth/fix":                   "sixth",
		"/srv/site":                                    "srv/site",
		"/":                                            "",
		"":                                             unknownProject,
	}
	dirs := make(map[string]bool)
	for dir := range tests {
		dirs[dir] = true
	}
	got := projectNames(dirs)
	for dir, want := range tests {
		assert.Equal(t, want, got[dir], dir)
	}
}

func TestProjectNames_AmbiguousWorktree(t *testing.T) {
	got := projectNames(map[string]bool{
		"/home/me/a/app": true, "/home/me/b/app": true, "/home/me/.t3/worktrees/app/main": true,
	})
	assert.Equal(t, "app", got["/home/me/.t3/worktrees/app/main"])
}

func TestWrite_AllFormats(t *testing.T) {
	kinds := map[string]*Report{
		"empty":    build(Options{}, nil),
		"one":      build(Options{}, []db.UsageMessage{msg("1", "a", "s", utc(1, 5, 9, 0), 1234.5)}),
		"machines": build(Options{}, []db.UsageMessage{msg("1", "a", "s", utc(1, 5, 9, 0), 1)}, nil),
	}
	for name, r := range kinds {
		t.Run(name, func(t *testing.T) {
			var text, md, js bytes.Buffer
			require.NoError(t, WriteText(&text, r, true))
			require.NoError(t, WriteMarkdown(&md, r))
			require.NoError(t, WriteJSON(&js, r))
			assert.NotContains(t, text.String(), "\x1b[", "no color outside a terminal")

			var back Report
			require.NoError(t, json.Unmarshal(js.Bytes(), &back))
			assert.Equal(t, 2026, back.Year)
			assert.NotContains(t, js.String(), "null")

			for _, out := range []string{text.String(), md.String()} {
				assert.Contains(t, out, "Claude Code Wrapped 2026")
				switch name {
				case "empty":
					assert.Contains(t, out, "No usage found for 2026.")
				case "one":
					assert.Contains(t, out, "$1,234.50")
					assert.Contains(t, out, "1 session")
					assert.NotContains(t, out, "Your machines")
				case "machines":
					assert.Contains(t, out, "Your machines")
					assert.Contains(t, out, "no data")
				}
			}
		})
	}
}

func TestWrite_HideProjects(t *testing.T) {
	r := build(Options{HideProjects: true}, []db.UsageMessage{msg("1", "a", "s", utc(1, 5, 9, 0), 1)})
	var text, md, js bytes.Buffer
	require.NoError(t, WriteText(&text, r, false))
	require.NoError(t, WriteMarkdown(&md, r))
	require.NoError(t, WriteJSON(&js, r))
	for _, out := range []string{text.String(), md.String(), js.String()} {
		assert.NotContains(t, out, "Projects/app")
		assert.Contains(t, out, "Project 1")
	}
}
