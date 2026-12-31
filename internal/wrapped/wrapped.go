package wrapped

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/cnu/claude-stats/internal/db"
	"github.com/cnu/claude-stats/internal/pricing"
)

const (
	topCount = 5
	// maxGap is the longest pause that still counts as active time.
	maxGap         = 15 * time.Minute
	syntheticModel = "<synthetic>"
	dateLayout     = "2006-01-02"
)

// The names of the work patterns.
const (
	labelEarly   = "Early bird"
	labelDay     = "Daytime builder"
	labelEvening = "Evening coder"
	labelNight   = "Night owl"
)

// Options configures a report.
type Options struct {
	Year         int
	Location     *time.Location // nil means local time
	HideProjects bool
}

// Report is the summary of one year.
type Report struct {
	Year     int             `json:"year"`
	Timezone string          `json:"timezone"`
	Machines []MachineReport `json:"machines"`
	Totals   Totals          `json:"totals"`
	Models   []Ranked        `json:"top_models"`
	Projects []Ranked        `json:"top_projects"`
	Tools    []Ranked        `json:"top_tools"`
	Pattern  Pattern         `json:"work_pattern"`
	Records  Records         `json:"records"`
	Cache    Cache           `json:"cache"`
	Months   []Month         `json:"months"`
}

// MachineReport describes the data that one source contributed. Messages that
// are in several sources are included in each of them.
type MachineReport struct {
	Name     string `json:"name"`
	FirstDay string `json:"first_day,omitempty"`
	LastDay  string `json:"last_day,omitempty"`
	Sessions int    `json:"sessions"`
}

// Totals holds the year totals.
type Totals struct {
	FirstDay     string  `json:"first_day,omitempty"`
	LastDay      string  `json:"last_day,omitempty"`
	Sessions     int     `json:"sessions"`
	ActiveDays   int     `json:"active_days"`
	Projects     int     `json:"projects"`
	Responses    int     `json:"responses"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheCreate  int64   `json:"cache_create_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// Tokens returns the number of tokens of all types.
func (t Totals) Tokens() int64 {
	return t.InputTokens + t.OutputTokens + t.CacheCreate + t.CacheRead
}

// Ranked is one entry of a top list.
type Ranked struct {
	Name    string  `json:"name"`
	Count   int     `json:"count"`
	CostUSD float64 `json:"cost_usd,omitempty"`
}

// Pattern describes when messages were written.
type Pattern struct {
	PeakHour    int     `json:"peak_hour"`
	PeakWeekday string  `json:"peak_weekday"`
	Label       string  `json:"label"`
	Hours       [24]int `json:"messages_by_hour"`
}

// Records holds the best values of the year.
type Records struct {
	StreakDays      int     `json:"longest_streak_days"`
	StreakStart     string  `json:"longest_streak_start,omitempty"`
	StreakEnd       string  `json:"longest_streak_end,omitempty"`
	BusiestDay      string  `json:"busiest_day,omitempty"`
	BusiestDayCost  float64 `json:"busiest_day_cost_usd"`
	LongestSession  string  `json:"longest_session_id,omitempty"`
	LongestProject  string  `json:"longest_session_project,omitempty"`
	LongestDay      string  `json:"longest_session_day,omitempty"`
	LongestActiveMs int64   `json:"longest_session_active_ms"`
}

// Cache holds the effect of prompt caching.
type Cache struct {
	HitRatio float64 `json:"hit_ratio"`
	SavedUSD float64 `json:"saved_usd"`
}

// Month is the usage of one month.
type Month struct {
	Month         string  `json:"month"`
	CostUSD       float64 `json:"cost_usd"`
	FavoriteModel string  `json:"favorite_model,omitempty"`
}

// YearRange returns the limits of a year in Unix milliseconds. The end is not
// part of the year.
func YearRange(year int, loc *time.Location) (from, to int64) {
	return time.Date(year, 1, 1, 0, 0, 0, 0, loc).UnixMilli(),
		time.Date(year+1, 1, 1, 0, 0, 0, 0, loc).UnixMilli()
}

// zoneName returns the name of a location, or its abbreviation at the end of
// the year for the local one, which has no name.
func zoneName(loc *time.Location, to int64) string {
	if loc == time.Local {
		return time.UnixMilli(to - 1).In(loc).Format("MST")
	}
	return loc.String()
}

type session struct {
	project           string
	first, last, busy int64
}

// Build computes the report from the messages of all sources.
func Build(sources []Source, opts Options) *Report {
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}
	from, to := YearRange(opts.Year, loc)
	day := func(ms int64) string { return time.UnixMilli(ms).In(loc).Format(dateLayout) }

	r := &Report{Year: opts.Year, Timezone: zoneName(loc, to), Machines: []MachineReport{}}
	inYear := make([]Source, len(sources))
	for i, src := range sources {
		kept := make([]db.UsageMessage, 0, len(src.Messages))
		sessions := make(map[string]bool)
		first, last := int64(math.MaxInt64), int64(0)
		for _, m := range src.Messages {
			if m.Timestamp < from || m.Timestamp >= to {
				continue
			}
			kept = append(kept, m)
			sessions[m.SessionID] = true
			first, last = min(first, m.Timestamp), max(last, m.Timestamp)
		}
		inYear[i] = Source{Name: src.Name, Messages: kept}
		machine := MachineReport{Name: src.Name, Sessions: len(sessions)}
		if len(kept) > 0 {
			machine.FirstDay, machine.LastDay = day(first), day(last)
		}
		r.Machines = append(r.Machines, machine)
	}

	messages := merge(inYear)

	// One source can lack the directory of a session that another one knows.
	sessionDir := make(map[string]string)
	for _, m := range messages {
		if sessionDir[m.SessionID] == "" {
			sessionDir[m.SessionID] = m.ProjectDir
		}
	}
	dirs := make(map[string]bool)
	for _, dir := range sessionDir {
		dirs[dir] = true
	}
	names := projectNames(dirs)

	var (
		sessions   = make(map[string]*session)
		days       = make(map[string]float64)
		models     = make(map[string]*Ranked)
		projects   = make(map[string]*Ranked)
		tools      = make(map[string]*Ranked)
		monthModel [12]map[string]*Ranked
		monthCost  [12]float64
		hours      [24]int
		weekdays   [7]int
	)
	for _, m := range messages {
		t := time.UnixMilli(m.Timestamp).In(loc)
		month := t.Month() - 1

		s, ok := sessions[m.SessionID]
		if !ok {
			s = &session{project: names[sessionDir[m.SessionID]], first: m.Timestamp, last: m.Timestamp}
			sessions[m.SessionID] = s
			add(projects, s.project, 1, 0)
		}
		if gap := m.Timestamp - s.last; gap < maxGap.Milliseconds() {
			s.busy += gap
		}
		s.last = m.Timestamp

		add(projects, s.project, 0, m.Cost)
		days[t.Format(dateLayout)] += m.Cost
		monthCost[month] += m.Cost
		hours[t.Hour()]++
		weekdays[t.Weekday()]++
		for _, name := range m.Tools {
			add(tools, name, 1, 0)
		}

		r.Totals.InputTokens += m.Input
		r.Totals.OutputTokens += m.Output
		r.Totals.CacheCreate += m.CacheCreate
		r.Totals.CacheRead += m.CacheRead
		r.Totals.CostUSD += m.Cost

		// Only one row of each API message has usage.
		if m.Role != "assistant" || m.Model == "" || m.Model == syntheticModel || tokens(m) == 0 {
			continue
		}
		r.Totals.Responses++
		model := pricing.NormalizeModel(m.Model)
		add(models, model, 1, m.Cost)
		if monthModel[month] == nil {
			monthModel[month] = make(map[string]*Ranked)
		}
		add(monthModel[month], model, 1, m.Cost)

		p := pricing.LookupPricing(m.Model)
		r.Cache.SavedUSD += (float64(m.CacheRead)*(p.InputPerMTok-p.CacheReadPerMTok) -
			float64(m.CacheCreate)*(p.CacheWritePerMTok-p.InputPerMTok)) / 1_000_000
	}

	r.Totals.Sessions = len(sessions)
	r.Totals.ActiveDays = len(days)
	r.Totals.Projects = len(projects)
	if n := len(messages); n > 0 {
		r.Totals.FirstDay, r.Totals.LastDay = day(messages[0].Timestamp), day(messages[n-1].Timestamp)
	}
	if total := r.Totals.CacheCreate + r.Totals.CacheRead; total > 0 {
		r.Cache.HitRatio = float64(r.Totals.CacheRead) / float64(total)
	}

	display := func(name string) string { return name }
	ranked := rank(projects)
	if opts.HideProjects {
		aliases := make(map[string]string, len(ranked))
		for i, p := range ranked {
			aliases[p.Name] = fmt.Sprintf("Project %d", i+1)
		}
		display = func(name string) string { return aliases[name] }
	}
	r.Models, r.Tools, r.Projects = top(rank(models)), top(rank(tools)), top(ranked)
	for i := range r.Projects {
		r.Projects[i].Name = display(r.Projects[i].Name)
	}

	for i, cost := range monthCost {
		entry := Month{Month: fmt.Sprintf("%d-%02d", opts.Year, i+1), CostUSD: cost}
		if list := rank(monthModel[i]); len(list) > 0 {
			entry.FavoriteModel = list[0].Name
		}
		r.Months = append(r.Months, entry)
	}

	if len(messages) > 0 {
		r.Pattern = workPattern(hours, weekdays)
	}
	r.Records = records(sessions, days, day)
	r.Records.LongestProject = display(r.Records.LongestProject)
	return r
}

func add(m map[string]*Ranked, name string, count int, cost float64) {
	e, ok := m[name]
	if !ok {
		e = &Ranked{Name: name}
		m[name] = e
	}
	e.Count += count
	e.CostUSD += cost
}

// rank sorts by cost, then by count, then by name.
func rank(m map[string]*Ranked) []Ranked {
	out := make([]Ranked, 0, len(m))
	for _, e := range m {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func top(list []Ranked) []Ranked {
	return list[:min(len(list), topCount)]
}

func workPattern(hours [24]int, weekdays [7]int) Pattern {
	hour, weekday := 0, 0
	for i, n := range hours {
		if n > hours[hour] {
			hour = i
		}
	}
	for i, n := range weekdays {
		if n > weekdays[weekday] {
			weekday = i
		}
	}

	label := labelNight
	switch {
	case hour >= 5 && hour < 11:
		label = labelEarly
	case hour >= 11 && hour < 17:
		label = labelDay
	case hour >= 17 && hour < 21:
		label = labelEvening
	}
	return Pattern{PeakHour: hour, PeakWeekday: time.Weekday(weekday).String(), Label: label, Hours: hours}
}

func records(sessions map[string]*session, days map[string]float64, day func(int64) string) Records {
	var r Records

	dates := make([]string, 0, len(days))
	for d := range days {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	start, prev := "", ""
	length := 0
	for _, d := range dates {
		if prev != "" && nextDay(prev) == d {
			length++
		} else {
			start, length = d, 1
		}
		if length > r.StreakDays {
			r.StreakDays, r.StreakStart, r.StreakEnd = length, start, d
		}
		if r.BusiestDay == "" || days[d] > r.BusiestDayCost {
			r.BusiestDay, r.BusiestDayCost = d, days[d]
		}
		prev = d
	}

	for id, s := range sessions {
		if r.LongestSession == "" || s.busy > r.LongestActiveMs ||
			(s.busy == r.LongestActiveMs && id < r.LongestSession) {
			r.LongestSession, r.LongestActiveMs = id, s.busy
			r.LongestProject, r.LongestDay = s.project, day(s.first)
		}
	}
	return r
}

// nextDay works on calendar dates in UTC, so that daylight saving time has no
// effect.
func nextDay(date string) string {
	t, err := time.Parse(dateLayout, date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format(dateLayout)
}
