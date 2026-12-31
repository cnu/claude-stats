package wrapped

import (
	"bytes"
	_ "embed" // for the fonts
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"strings"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

//go:embed fonts/BricolageGrotesque-500.ttf
var mediumTTF []byte

//go:embed fonts/BricolageGrotesque-800.ttf
var boldTTF []byte

// ErrNoUsage means that the year has no usage to draw.
var ErrNoUsage = errors.New("no usage found")

const (
	imageMargin = 72
	// minTextSize is the smallest size that is legible on a phone.
	minTextSize = 28

	dialInner = 172.0 // the bars start here
	dialOuter = 330.0 // the bar of the peak hour ends here
	dialBar   = 28.0  // width of a bar
	dialStub  = 6.0   // length of the bar of an hour without messages
)

// palette is the colors of an image. Each work pattern has its own, taken from
// the sky at that time of day.
type palette struct {
	background, ink, muted, bar, accent color.RGBA
}

func rgb(hex uint32) color.RGBA {
	return color.RGBA{R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 0xff}
}

func paletteFor(label string) palette {
	switch label {
	case labelEarly:
		return palette{rgb(0xFFD3BF), rgb(0x3B1530), rgb(0x7A4152), rgb(0xE59A8F), rgb(0xB8235A)}
	case labelDay:
		return palette{rgb(0xC9E6F4), rgb(0x0C2938), rgb(0x3F6275), rgb(0x86B9D2), rgb(0xD63F17)}
	case labelEvening:
		return palette{rgb(0x4A1A3C), rgb(0xFFEDE3), rgb(0xD9A9BC), rgb(0x8E4A72), rgb(0xFF8A57)}
	default:
		return palette{rgb(0x141A3A), rgb(0xF2F0FF), rgb(0xA3ABD6), rgb(0x4A55A0), rgb(0xF7CB46)}
	}
}

// stat is one number with its caption.
type stat struct{ value, caption string }

// WriteImage writes the highlights of the report as a PNG for sharing. It has
// no project names, tool names, or machine names. It returns ErrNoUsage if the
// year is empty.
func WriteImage(w io.Writer, r *Report, landscape bool) error {
	if r.Totals.Sessions == 0 {
		return fmt.Errorf("%w for %d", ErrNoUsage, r.Year)
	}
	width, height := 1080, 1350
	if landscape {
		width, height = 1600, 900
	}
	c, err := newCanvas(width, height, paletteFor(r.Pattern.Label))
	if err != nil {
		return err
	}

	stats := imageStats(r)
	covers := dateRange(r.Totals.FirstDay, r.Totals.LastDay)
	if landscape {
		c.text(c.bold, 84, imageMargin, 140, 640, c.colors.ink, "Claude Code")
		c.text(c.bold, 84, imageMargin, 226, 640, c.colors.ink, fmt.Sprintf("Wrapped %d", r.Year))
		c.stats(stats, 2, imageMargin, 366, 340, 150)
		c.dial(r.Pattern, 1180, 415)
	} else {
		c.text(c.bold, 72, imageMargin, 132, float64(width-2*imageMargin), c.colors.ink, heading(r))
		c.dial(r.Pattern, float64(width)/2, 540)
		c.stats(stats, 3, imageMargin, 1010, 324, 144)
	}
	baseline := float64(height - 56)
	c.text(c.medium, 30, imageMargin, baseline, 400, c.colors.muted, covers)
	const credit = "github.com/cnu/claude-stats"
	c.text(c.medium, 30, float64(width-imageMargin)-c.measure(c.medium, 30, credit), baseline, 500, c.colors.muted, credit)
	if c.err != nil {
		return c.err
	}

	// Encode first, so that an error does not leave a partial image.
	var b bytes.Buffer
	if err := png.Encode(&b, c.img); err != nil {
		return fmt.Errorf("encode image: %w", err)
	}
	if _, err := w.Write(b.Bytes()); err != nil {
		return fmt.Errorf("write image: %w", err)
	}
	return nil
}

func imageStats(r *Report) []stat {
	t := r.Totals
	cost, _, _ := strings.Cut(money(t.CostUSD), ".")
	if t.CostUSD < 100 {
		cost = money(t.CostUSD)
	}
	out := []stat{
		{compact(t.Tokens()), "tokens"},
		{cost, "at API prices"},
		{number(t.Sessions), plural(t.Sessions, "session")},
		{number(t.ActiveDays), "active " + plural(t.ActiveDays, "day")},
		{number(r.Records.StreakDays), "days in a row"},
	}
	if r.Records.StreakDays == 1 {
		out[4].caption = "day in a row"
	}
	if len(r.Models) > 0 {
		out = append(out, stat{modelTitle(r.Models[0].Name), "top model"})
	}
	return out
}

// modelTitle makes a model ID readable: claude-opus-5-5 becomes Opus 5.5.
func modelTitle(id string) string {
	rest, ok := strings.CutPrefix(id, "claude-")
	if !ok {
		return id
	}
	var words []string
	afterNumber := false
	for _, part := range strings.Split(rest, "-") {
		if part == "" {
			continue
		}
		isNumber := strings.Trim(part, "0123456789") == ""
		switch {
		case isNumber && len(part) >= 6: // a release date
			continue
		case isNumber && afterNumber:
			words[len(words)-1] += "." + part
		default:
			runes := []rune(part)
			runes[0] = unicode.ToUpper(runes[0])
			words = append(words, string(runes))
		}
		afterNumber = isNumber
	}
	if len(words) == 0 {
		return id
	}
	return strings.Join(words, " ")
}

// canvas draws on an image. It keeps the first error.
type canvas struct {
	img          *image.RGBA
	colors       palette
	medium, bold *opentype.Font
	err          error
}

func newCanvas(width, height int, colors palette) (*canvas, error) {
	c := &canvas{img: image.NewRGBA(image.Rect(0, 0, width, height)), colors: colors}
	var err error
	if c.medium, err = opentype.Parse(mediumTTF); err != nil {
		return nil, fmt.Errorf("parse font: %w", err)
	}
	if c.bold, err = opentype.Parse(boldTTF); err != nil {
		return nil, fmt.Errorf("parse font: %w", err)
	}
	draw.Draw(c.img, c.img.Bounds(), image.NewUniform(colors.background), image.Point{}, draw.Src)
	return c, nil
}

// stats draws the numbers in a grid. The first baseline is y.
func (c *canvas) stats(list []stat, columns int, x, y, columnWidth, rowHeight float64) {
	for i, s := range list {
		left := x + float64(i%columns)*columnWidth
		baseline := y + float64(i/columns)*rowHeight
		c.text(c.bold, 72, left, baseline, columnWidth-32, c.colors.ink, s.value)
		c.text(c.medium, 32, left, baseline+44, columnWidth-32, c.colors.muted, s.caption)
	}
}

// dial draws the messages of each hour as a 24-hour clock with midnight at the
// top, and the name of the pattern in the center.
func (c *canvas) dial(p Pattern, x, y float64) {
	highest := 1
	for _, n := range p.Hours {
		highest = max(highest, n)
	}
	length := func(hour int) float64 {
		return max(dialStub, float64(p.Hours[hour])/float64(highest)*(dialOuter-dialInner))
	}
	for hour := range p.Hours {
		// Each bar is in the middle of its hour.
		angle := (float64(hour) + 0.5) / 24 * 2 * math.Pi
		fill := c.colors.bar
		if hour == p.PeakHour {
			fill = c.colors.accent
		}
		c.bar(x, y, angle, dialInner, dialInner+length(hour), fill)
	}
	for _, hour := range []int{0, 6, 12, 18} {
		angle := float64(hour) / 24 * 2 * math.Pi
		// The label is just outside the two bars that it is between.
		radius := dialInner + max(length(hour), length((hour+23)%24)) + 34
		c.centered(c.medium, 30, x+radius*math.Sin(angle), y-radius*math.Cos(angle)+10, 60, c.colors.muted, fmt.Sprintf("%02d", hour))
	}

	first, second, _ := strings.Cut(p.Label, " ")
	c.centered(c.bold, 68, x, y-22, 2*dialInner-60, c.colors.ink, first)
	c.centered(c.bold, 68, x, y+42, 2*dialInner-60, c.colors.ink, second)
	c.centered(c.medium, 30, x, y+92, 2*dialInner-100, c.colors.accent, peakHours(p))
}

// bar fills a rectangle that points away from the center (x, y). The angle is
// clockwise from the top.
func (c *canvas) bar(x, y, angle, from, to float64, fill color.Color) {
	sin, cos := math.Sincos(angle)
	corners := [][2]float64{{-dialBar / 2, from}, {dialBar / 2, from}, {dialBar / 2, to}, {-dialBar / 2, to}}
	left, top, right, bottom := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for i, p := range corners {
		side, distance := p[0], p[1]
		px, py := x+distance*sin+side*cos, y-distance*cos+side*sin
		corners[i] = [2]float64{px, py}
		left, right = min(left, px), max(right, px)
		top, bottom = min(top, py), max(bottom, py)
	}

	// Work only on the area of the bar, because the canvas is large.
	area := image.Rect(int(math.Floor(left)), int(math.Floor(top)), int(math.Ceil(right)), int(math.Ceil(bottom)))
	path := vector.NewRasterizer(area.Dx(), area.Dy())
	for i, p := range corners {
		px, py := float32(p[0]-float64(area.Min.X)), float32(p[1]-float64(area.Min.Y))
		if i == 0 {
			path.MoveTo(px, py)
		} else {
			path.LineTo(px, py)
		}
	}
	path.ClosePath()
	path.Draw(c.img, area, image.NewUniform(fill), image.Point{})
}

func (c *canvas) centered(f *opentype.Font, size, x, y, maxWidth float64, fill color.Color, s string) {
	s, size = c.fit(f, size, maxWidth, s)
	c.text(f, size, x-c.measure(f, size, s)/2, y, maxWidth, fill, s)
}

// text draws s with its baseline at y. Text that is wider than maxWidth gets
// smaller, and is then shortened.
func (c *canvas) text(f *opentype.Font, size, x, y, maxWidth float64, fill color.Color, s string) {
	s, size = c.fit(f, size, maxWidth, s)
	face := c.face(f, size)
	if face == nil {
		return
	}
	defer face.Close() //nolint:errcheck
	d := font.Drawer{
		Dst: c.img, Src: image.NewUniform(fill), Face: face,
		Dot: fixed.Point26_6{X: fixed.Int26_6(x * 64), Y: fixed.Int26_6(y * 64)},
	}
	d.DrawString(s)
}

func (c *canvas) fit(f *opentype.Font, size, maxWidth float64, s string) (string, float64) {
	s = drawable(f, s)
	for size > minTextSize && c.measure(f, size, s) > maxWidth {
		size = max(minTextSize, size-2)
	}
	if c.measure(f, size, s) <= maxWidth {
		return s, size
	}
	runes := []rune(s)
	for len(runes) > 0 && c.measure(f, size, string(runes)+"…") > maxWidth {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + "…", size
}

func (c *canvas) measure(f *opentype.Font, size float64, s string) float64 {
	face := c.face(f, size)
	if face == nil {
		return 0
	}
	defer face.Close() //nolint:errcheck
	return float64(font.MeasureString(face, s)) / 64
}

func (c *canvas) face(f *opentype.Font, size float64) font.Face {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		if c.err == nil {
			c.err = fmt.Errorf("load font: %w", err)
		}
		return nil
	}
	return face
}

// drawable replaces the characters that the font does not have.
func drawable(f *opentype.Font, s string) string {
	var buf sfnt.Buffer
	return strings.Map(func(r rune) rune {
		if i, err := f.GlyphIndex(&buf, r); err != nil || i == 0 {
			return '?'
		}
		return r
	}, s)
}
