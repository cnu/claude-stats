package wrapped

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

const (
	cardWidth = 64 // inside the border
	barWidth  = 24
	// minLabelWidth fits the longest fixed label.
	minLabelWidth = 18
)

// card is one section of the text and Markdown output.
type card struct {
	title string
	rows  [][]string // the first column is the label
	bars  []float64  // optional, one for each row, 0 to 1
}

// WriteJSON writes the report as JSON.
func WriteJSON(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("write json: %w", err)
	}
	return nil
}

// WriteMarkdown writes the report as Markdown.
func WriteMarkdown(w io.Writer, r *Report) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", heading(r))
	if r.Totals.Sessions == 0 {
		b.WriteString(emptyText(r) + "\n")
	}
	for _, c := range cards(r) {
		fmt.Fprintf(&b, "## %s\n\n", c.title)
		columns := 0
		for _, row := range c.rows {
			columns = max(columns, len(row))
		}
		b.WriteString("|" + strings.Repeat("   |", columns) + "\n|" + strings.Repeat("---|", columns) + "\n")
		for _, row := range c.rows {
			b.WriteString("|")
			for i := range columns {
				cell := ""
				if i < len(row) {
					cell = strings.ReplaceAll(row[i], "|", "\\|")
				}
				b.WriteString(" " + cell + " |")
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write markdown: %w", err)
	}
	return nil
}

// WriteText writes the report as cards for a terminal. It uses color only if w
// is a terminal that supports it and color is true.
func WriteText(w io.Writer, r *Report, color bool) error {
	renderer := lipgloss.NewRenderer(w)
	style := func(c string) lipgloss.Style {
		if !color {
			return renderer.NewStyle()
		}
		return renderer.NewStyle().Foreground(lipgloss.Color(c))
	}
	accent, muted, value := style("#DA7756"), style("#8C8C8C"), style("#8FBE6A")
	if color {
		accent = accent.Bold(true)
	}
	border := renderer.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1).Width(cardWidth + 2)
	if color {
		border = border.BorderForeground(lipgloss.Color("#4A4A4A"))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n  %s\n\n", accent.Render(heading(r)))
	if r.Totals.Sessions == 0 {
		b.WriteString("  " + emptyText(r) + "\n")
	}
	for _, c := range cards(r) {
		lines := []string{accent.Render(c.title)}

		widths := make([]int, 0, 3)
		for _, row := range c.rows {
			for i, cell := range row {
				if i == len(widths) {
					widths = append(widths, 0)
				}
				widths[i] = max(widths[i], lipgloss.Width(cell))
			}
		}
		// If the row is too wide, the label gives way first, then the last column.
		rest := 0
		for _, width := range widths[1:] {
			rest += width + 2
		}
		if c.bars != nil {
			rest += barWidth + 2
		}
		if over := rest + min(widths[0], minLabelWidth) - cardWidth; over > 0 {
			widths[len(widths)-1] -= over
			rest -= over
		}
		widths[0] = min(widths[0], cardWidth-rest)

		for i, row := range c.rows {
			line := muted.Render(pad(row[0], widths[0]))
			if c.bars != nil {
				full := int(c.bars[i]*barWidth + 0.5)
				if full == 0 && c.bars[i] > 0 {
					full = 1
				}
				line += "  " + accent.Render(strings.Repeat("█", full)) + strings.Repeat(" ", barWidth-full)
			}
			for j, cell := range row[1:] {
				line += "  " + value.Render(pad(cell, widths[j+1]))
			}
			lines = append(lines, line)
		}
		b.WriteString(border.Render(strings.Join(lines, "\n")) + "\n")
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write text: %w", err)
	}
	return nil
}

// pad makes s exactly width cells wide, and shortens it if necessary.
func pad(s string, width int) string {
	if lipgloss.Width(s) > width {
		runes := []rune(s)
		for len(runes) > 0 && lipgloss.Width(string(runes))+1 > width {
			runes = runes[:len(runes)-1]
		}
		s = string(runes) + "…"
	}
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}

func heading(r *Report) string {
	return fmt.Sprintf("Claude Code Wrapped %d", r.Year)
}

func emptyText(r *Report) string {
	return fmt.Sprintf("No usage found for %d.", r.Year)
}

func cards(r *Report) []card {
	t := r.Totals
	if t.Sessions == 0 {
		return nil
	}

	out := []card{{title: "Your year", rows: [][]string{
		{"Data covers", dateRange(t.FirstDay, t.LastDay)},
		{"Cost at API prices", money(t.CostUSD)},
		{"Tokens", compact(t.Tokens())},
		{"Output tokens", compact(t.OutputTokens)},
		{"Sessions", number(t.Sessions)},
		{"Claude responses", number(t.Responses)},
		{"Active days", number(t.ActiveDays)},
		{"Projects", number(t.Projects)},
	}}}

	if len(r.Machines) > 1 {
		c := card{title: "Your machines"}
		for _, m := range r.Machines {
			covers := "no data"
			if m.FirstDay != "" {
				covers = dateRange(m.FirstDay, m.LastDay)
			}
			c.rows = append(c.rows, []string{m.Name, count(m.Sessions, "session"), covers})
		}
		out = append(out, c)
	}

	if len(r.Models) > 0 {
		out = append(out, card{title: "Top models", rows: rankedRows(r.Models, "response")})
	}
	out = append(out, card{title: "Top projects", rows: rankedRows(r.Projects, "session")})
	if len(r.Tools) > 0 {
		c := card{title: "Top tools"}
		for i, e := range r.Tools {
			c.rows = append(c.rows, []string{fmt.Sprintf("%d. %s", i+1, e.Name), count(e.Count, "use")})
		}
		out = append(out, c)
	}

	rec := r.Records
	out = append(out,
		card{title: r.Pattern.Label, rows: [][]string{
			{"Peak hour", peakHours(r.Pattern)},
			{"Peak weekday", r.Pattern.PeakWeekday},
			{"Timezone", r.Timezone},
		}},
		card{title: "Records", rows: [][]string{
			{"Longest streak", fmt.Sprintf("%d %s, %s", rec.StreakDays, plural(rec.StreakDays, "day"), dateRange(rec.StreakStart, rec.StreakEnd))},
			{"Busiest day", money(rec.BusiestDayCost) + ", " + shortDate(rec.BusiestDay)},
			{"Longest session", duration(rec.LongestActiveMs) + " active, " + shortDate(rec.LongestDay)},
			{"", rec.LongestProject},
		}},
		card{title: "Prompt cache", rows: [][]string{
			{"Hit ratio", fmt.Sprintf("%.1f%%", r.Cache.HitRatio*100)},
			{"Saved by caching", money(r.Cache.SavedUSD)},
		}})

	months := card{title: "Month by month"}
	highest := 0.0
	for _, m := range r.Months {
		highest = max(highest, m.CostUSD)
	}
	for _, m := range r.Months {
		bar := 0.0
		if highest > 0 {
			bar = m.CostUSD / highest
		}
		label := m.Month
		if d, err := time.Parse("2006-01", m.Month); err == nil {
			label = d.Format("Jan")
		}
		months.rows = append(months.rows, []string{label, money(m.CostUSD), m.FavoriteModel})
		months.bars = append(months.bars, bar)
	}
	return append(out, months)
}

func peakHours(p Pattern) string {
	return fmt.Sprintf("%02d:00–%02d:00", p.PeakHour, (p.PeakHour+1)%24)
}

func rankedRows(list []Ranked, unit string) [][]string {
	rows := make([][]string, 0, len(list))
	for i, e := range list {
		rows = append(rows, []string{fmt.Sprintf("%d. %s", i+1, e.Name), money(e.CostUSD), count(e.Count, unit)})
	}
	return rows
}

func plural(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return unit + "s"
}

func count(n int, unit string) string {
	return number(n) + " " + plural(n, unit)
}

func shortDate(date string) string {
	t, err := time.Parse(dateLayout, date)
	if err != nil {
		return date
	}
	return t.Format("Jan 2")
}

func dateRange(from, to string) string {
	if from == to {
		return shortDate(from)
	}
	return shortDate(from) + " – " + shortDate(to)
}

func duration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

func compact(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	default:
		return number(int(n))
	}
}

func money(v float64) string {
	if v < 0 {
		return "-" + money(-v)
	}
	whole, cents, _ := strings.Cut(strconv.FormatFloat(v, 'f', 2, 64), ".")
	n, _ := strconv.Atoi(whole)
	return "$" + number(n) + "." + cents
}

func number(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
