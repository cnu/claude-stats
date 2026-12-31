package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cnu/claude-stats/internal/db"
	"github.com/cnu/claude-stats/internal/wrapped"
	"github.com/spf13/cobra"
)

var (
	wrappedYear         int
	wrappedFormat       string
	wrappedOutput       string
	wrappedInclude      []string
	wrappedHideProjects bool
	wrappedSkipIngest   bool
	wrappedLandscape    bool
)

var wrappedCmd = &cobra.Command{
	Use:   "wrapped",
	Short: "Show your year in review",
	Long: "Show a summary of one year: totals, top models, projects and tools, work pattern, records, and costs.\n\n" +
		"To combine several machines, run `claude-stats export dump -o other.db` on each other machine, copy the " +
		"file here, and add it with --include. Included files are not changed or imported.",
	Example: "  claude-stats wrapped --year 2026\n" +
		"  claude-stats wrapped --include laptop.db --format markdown -o wrapped.md\n" +
		"  claude-stats wrapped --format png -o wrapped.png",
	Args: cobra.NoArgs,
	RunE: runWrapped,
}

func init() {
	wrappedCmd.Flags().IntVar(&wrappedYear, "year", 0, "Year to show (default: this year, or last year in January)")
	wrappedCmd.Flags().StringVar(&wrappedFormat, "format", "text", "Output format: text, json, markdown, png")
	wrappedCmd.Flags().BoolVar(&wrappedLandscape, "landscape", false, "Make a wide png (1600x900) instead of a tall one (1080x1350)")
	wrappedCmd.Flags().StringVarP(&wrappedOutput, "output", "o", "", "Output file (default: stdout; required for png)")
	wrappedCmd.Flags().StringArrayVar(&wrappedInclude, "include", nil, "Database dump of another machine to combine (repeatable)")
	wrappedCmd.Flags().BoolVar(&wrappedHideProjects, "hide-projects", false, "Replace project names, for sharing")
	wrappedCmd.Flags().BoolVar(&wrappedSkipIngest, "skip-ingest", false, "Do not ingest new files first")

	rootCmd.AddCommand(wrappedCmd)
}

func runWrapped(cmd *cobra.Command, args []string) error {
	switch wrappedFormat {
	case "text", "json", "markdown":
		if wrappedLandscape {
			return errors.New("--landscape needs --format png")
		}
	case "png":
		if wrappedOutput == "" {
			return errors.New("--format png needs an output file: add -o wrapped.png")
		}
	default:
		return fmt.Errorf("unknown format %q: use text, json, markdown, or png", wrappedFormat)
	}

	// The database can be a new file, which os.SameFile cannot compare.
	if wrappedOutput != "" && absPath(wrappedOutput) == absPath(dbPath) {
		return fmt.Errorf("the output file %s is a database of the report", wrappedOutput)
	}
	if out, err := os.Stat(wrappedOutput); err == nil {
		for _, path := range append([]string{dbPath}, wrappedInclude...) {
			if info, err := os.Stat(path); err == nil && os.SameFile(out, info) {
				return fmt.Errorf("the output file %s is a database of the report", wrappedOutput)
			}
		}
	}

	loc := getTimezone()
	year := wrappedYear
	if year == 0 {
		year = defaultWrappedYear(time.Now().In(loc))
	}
	from, to := wrapped.YearRange(year, loc)

	// Read the included files first, so that a bad one fails before the ingest.
	included, err := loadIncluded(wrappedInclude, from, to)
	if err != nil {
		return err
	}

	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Close() //nolint:errcheck

	loadPricing(cmd.Context())
	if !wrappedSkipIngest {
		quickIngest(database)
	}

	local, err := loadSource(database, "this machine", from, to)
	if err != nil {
		return err
	}
	report := wrapped.Build(append([]wrapped.Source{local}, included...), wrapped.Options{
		Year:         year,
		Location:     loc,
		HideProjects: wrappedHideProjects,
	})

	// Draw before the output file is created, so that an error leaves no file.
	var image bytes.Buffer
	if wrappedFormat == "png" {
		if err := wrapped.WriteImage(&image, report, wrappedLandscape); err != nil {
			return err
		}
	}

	w, cleanup, err := getOutputWriter(wrappedOutput)
	if err != nil {
		return err
	}
	defer cleanup()

	switch wrappedFormat {
	case "png":
		if _, err := image.WriteTo(w); err != nil {
			return fmt.Errorf("write image: %w", err)
		}
		return nil
	case "json":
		return wrapped.WriteJSON(w, report)
	case "markdown":
		return wrapped.WriteMarkdown(w, report)
	default:
		return wrapped.WriteText(w, report, !noColor)
	}
}

func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// defaultWrappedYear returns the current year, but the last one in January,
// when the new year has almost no data.
func defaultWrappedYear(now time.Time) int {
	if now.Month() == time.January {
		return now.Year() - 1
	}
	return now.Year()
}

func loadIncluded(paths []string, from, to int64) ([]wrapped.Source, error) {
	var seen []os.FileInfo
	if info, err := os.Stat(dbPath); err == nil {
		seen = append(seen, info)
	}

	var out []wrapped.Source
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("include database: %w", err)
		}
		for _, other := range seen {
			if os.SameFile(info, other) {
				return nil, fmt.Errorf("include %s: this database is already part of the report", path)
			}
		}
		seen = append(seen, info)

		src, err := loadIncludedFile(path, from, to)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, nil
}

func loadIncludedFile(path string, from, to int64) (wrapped.Source, error) {
	database, err := db.OpenReadOnly(path)
	if errors.Is(err, db.ErrOldSchema) {
		return wrapped.Source{}, fmt.Errorf("include %s: %w; on that machine, upgrade claude-stats, "+
			"run `claude-stats ingest` and `claude-stats recalc`, and export the dump again", path, err)
	}
	if err != nil {
		return wrapped.Source{}, fmt.Errorf("include %s: %w", path, err)
	}
	defer database.Close() //nolint:errcheck

	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return loadSource(database, name, from, to)
}

func loadSource(database *db.DB, name string, from, to int64) (wrapped.Source, error) {
	needs, err := database.NeedsUsageRepair()
	if err != nil {
		return wrapped.Source{}, fmt.Errorf("check usage of %s: %w", name, err)
	}
	if needs {
		fmt.Fprintf(os.Stderr, "Warning: the totals of %s are too high, because older messages have double-counted usage. "+
			"Run `claude-stats recalc` on that database to correct them.\n", name)
	}
	messages, err := database.GetUsageMessages(from, to)
	if err != nil {
		return wrapped.Source{}, fmt.Errorf("read messages of %s: %w", name, err)
	}
	return wrapped.Source{Name: name, Messages: messages}, nil
}
