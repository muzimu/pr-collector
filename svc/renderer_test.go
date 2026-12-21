package svc

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"pr-collector/github"
)

func TestRendererEmbedsHTMXAndParsesFragments(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer() error = %v", err)
	}

	asset, err := fs.ReadFile(renderer.StaticFS(), "htmx-2.0.10.min.js")
	if err != nil {
		t.Fatalf("read embedded htmx asset: %v", err)
	}
	if len(asset) < 10000 || !bytes.Contains(asset, []byte("htmx")) {
		t.Fatal("embedded htmx asset is missing or incomplete")
	}
	feedbackCSS, err := fs.ReadFile(renderer.StaticFS(), "feedback.css")
	if err != nil {
		t.Fatalf("read embedded feedback stylesheet: %v", err)
	}
	if !bytes.Contains(feedbackCSS, []byte(".feedback-card")) {
		t.Fatal("embedded feedback stylesheet is missing error fragment styles")
	}

	for _, name := range []string{
		"htmx_head",
		"leaderboard_rows",
		"leaderboard_page",
		"leaderboard_stats",
		"card_preview",
		"refresh_status",
		"error_fragment",
	} {
		if renderer.HTMLTemplate().Lookup(name) == nil {
			t.Fatalf("template %q was not parsed", name)
		}
	}

	if got := string(asset[:min(len(asset), 100)]); strings.TrimSpace(got) == "" {
		t.Fatal("embedded htmx asset starts with empty content")
	}

	var rendered bytes.Buffer
	err = renderer.HTMLTemplate().ExecuteTemplate(&rendered, "status.html", map[string]any{
		"Success":   true,
		"Title":     "完成",
		"Message":   "操作成功",
		"ReturnURL": "/",
	})
	if err != nil {
		t.Fatalf("render status page: %v", err)
	}
	if strings.Contains(rendered.String(), "ZgotmplZ") {
		t.Fatal("status page contains a template escaping error")
	}
}

func TestRendererUsesLeaderboardScore(t *testing.T) {
	renderer, err := NewRendererWithScoreMaxRaw(100000)
	if err != nil {
		t.Fatalf("NewRendererWithScoreMaxRaw() error = %v", err)
	}
	prs := []github.PRInfo{
		{Repo: "a/b", RepoStars: 1023},
		{Repo: "a/b", RepoStars: 1023},
		{Repo: "c/d", RepoStars: 1},
	}

	svg := renderer.RenderSVG("alice", "default", prs, 0)
	want := calculateScore(calculateRawScore(prs).raw, 100000)
	if !strings.Contains(svg, fmt.Sprintf(">%.1f</text>", want)) {
		t.Fatalf("rendered SVG does not contain leaderboard score %.1f", want)
	}
}

func TestRendererSVGRepositoryRows(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	// 两个长标签可以并排，第三个必须换行。标题应保留未截断的仓库名。
	prs := []github.PRInfo{
		{Repo: "owner/" + strings.Repeat("W", 30), RepoStars: 125000},
		{Repo: "another/team-tools-and-integrations", RepoStars: 8000},
		{Repo: "example/documentation-&-examples", RepoStars: 900},
	}
	for _, style := range []string{"default", "dark"} {
		t.Run(style, func(t *testing.T) {
			var heights [4]int
			for top := range heights {
				svg := renderer.RenderSVG(strings.Repeat("W", 39), style, prs, top)
				var card struct {
					XMLName xml.Name `xml:"svg"`
					Height  int      `xml:"height,attr"`
					ViewBox string   `xml:"viewBox,attr"`
					Repos   []string `xml:"g>g>title"`
				}
				if err := xml.Unmarshal([]byte(svg), &card); err != nil {
					t.Fatalf("top=%d: invalid SVG: %v", top, err)
				}
				if card.ViewBox != fmt.Sprintf("0 0 800 %d", card.Height) || len(card.Repos) != top {
					t.Fatalf("top=%d: unexpected card layout: %+v", top, card)
				}
				for i, title := range card.Repos {
					if !strings.HasPrefix(title, prs[i].Repo) {
						t.Fatalf("repo %d: got title %q, want full name %q", i, title, prs[i].Repo)
					}
				}
				heights[top] = card.Height
			}
			if heights[0] >= heights[1] || heights[1] != heights[2] || heights[2] >= heights[3] {
				t.Fatalf("unexpected heights for 0, 1, 2 and 3 repositories: %v", heights)
			}
		})
	}
}
