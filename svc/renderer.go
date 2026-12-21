package svc

import (
	"bytes"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"io/fs"
	"pr-collector/github"
	"sort"
	"strconv"
	"strings"
	texttemplate "text/template"
	"unicode/utf8"
)

//go:embed tmpl/svg/*.svg tmpl/svg/*.tmpl
var svgFS embed.FS

//go:embed tmpl/html/*.html
var htmlFS embed.FS

//go:embed static/*
var embeddedStaticFS embed.FS

// RepoInfo 单仓库摘要（用于 SVG 徽章展示 Top N）
type RepoInfo struct {
	Name      string
	Label     string // 卡片中显示的仓库名
	Stars     int
	StarsText string // 格式化后的 star 数量（如 1.2k）
	StarsX    int    // 星标图标在标签内的 x 坐标
	PRCount   int
	Width     int // 标签宽度
	Offset    int // 标签在当前行中的 x 偏移
	Row       int // 标签所在行号，从 0 开始
}

// SVGBadgeData SVG 模板渲染数据
type SVGBadgeData struct {
	Username   string
	TotalPRs   int
	TotalRepos int
	TopRepos   []RepoInfo // 按 Stars 降序的 Top N 仓库，空则不展示仓库列表
	Score      float64    // Trend Score
	Height     int        // SVG 高度，根据 TopRepos 数量自动计算
}

// Renderer SVG 和 HTML 模板渲染器
type Renderer struct {
	svgTemplates  map[string]*texttemplate.Template
	htmlTemplates *htmltemplate.Template
	staticFiles   fs.FS
	scoreMaxRaw   float64
}

// repoAgg 仓库聚合（用于 RenderSVG 内部分组统计）
type repoAgg struct {
	stars   int
	prCount int
}

// truncateName 保留仓库名的首尾，避免长组织名把项目名完全挤掉。
func truncateName(name string, maxLen int) string {
	chars := []rune(name)
	if len(chars) <= maxLen {
		return name
	}
	if maxLen <= 1 {
		return string(chars[:maxLen])
	}
	left := (maxLen - 1) / 2
	right := maxLen - 1 - left
	return string(chars[:left]) + "…" + string(chars[len(chars)-right:])
}

// formatStars 将 star 数量格式化为紧凑可读字符串
func formatStars(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(n)
	case n < 10000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	case n < 1000000:
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	case n < 100000000:
		return fmt.Sprintf("%.1fm", float64(n)/1000000)
	default:
		return fmt.Sprintf("%.0fm", float64(n)/1000000)
	}
}

// NewRenderer 加载并编译全部模板
func NewRenderer() (*Renderer, error) {
	return NewRendererWithScoreMaxRaw(0)
}

// NewRendererWithScoreMaxRaw 使用指定 raw 上限加载并编译全部模板
func NewRendererWithScoreMaxRaw(maxRaw int) (*Renderer, error) {
	// 自定义模板函数
	funcMap := texttemplate.FuncMap{
		"sub": func(a, b int) int { return a - b },
		"mul": func(a, b int) int { return a * b },
	}

	// 每个主题和共用布局单独编译，避免同名的 theme 模板相互覆盖。
	svgTemplates := make(map[string]*texttemplate.Template)
	entries, err := svgFS.ReadDir("tmpl/svg")
	if err != nil {
		return nil, fmt.Errorf("read svg template dir: %w", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".svg") {
			continue
		}
		tmpl, err := texttemplate.New(e.Name()).Funcs(funcMap).ParseFS(svgFS, "tmpl/svg/*.tmpl", "tmpl/svg/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("parse svg template %s: %w", e.Name(), err)
		}
		svgTemplates[strings.TrimSuffix(e.Name(), ".svg")] = tmpl
	}

	// 加载 HTML 模板（带自定义函数 add、sub、formatStars）
	htmlFuncMap := htmltemplate.FuncMap{
		"add":         func(a, b int) int { return a + b },
		"sub":         func(a, b int) int { return a - b },
		"formatStars": formatStars,
	}
	htmlTemplates, err := htmltemplate.New("").Funcs(htmlFuncMap).ParseFS(htmlFS, "tmpl/html/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse html templates: %w", err)
	}
	staticFiles, err := fs.Sub(embeddedStaticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("open embedded static files: %w", err)
	}

	return &Renderer{
		svgTemplates:  svgTemplates,
		htmlTemplates: htmlTemplates,
		staticFiles:   staticFiles,
		scoreMaxRaw:   normalizeScoreMaxRaw(maxRaw),
	}, nil
}

// RenderSVG 根据风格渲染 SVG 徽章
// topN: 展示前 N 个仓库（按 Stars 降序），0 表示不展示仓库列表
func (r *Renderer) RenderSVG(username, style string, prs []github.PRInfo, topN int) string {
	data := SVGBadgeData{
		Username: username,
		TotalPRs: len(prs),
		Height:   164,
	}

	// 按仓库分组，统计 Stars 和 PR 数
	repoMap := make(map[string]*repoAgg)
	for _, pr := range prs {
		ra, ok := repoMap[pr.Repo]
		if !ok {
			ra = &repoAgg{stars: pr.RepoStars}
			repoMap[pr.Repo] = ra
		}
		ra.prCount++
	}
	data.TotalRepos = len(repoMap)

	// Trend Score：复用排行榜评分规则
	data.Score = calculateScore(calculateRawScore(prs).raw, r.scoreMaxRaw)

	// Top N：按 Stars 降序排列
	if topN > 0 && len(repoMap) > 0 {
		type entry struct {
			name  string
			stars int
			count int
		}
		sorted := make([]entry, 0, len(repoMap))
		for name, ra := range repoMap {
			sorted = append(sorted, entry{name, ra.stars, ra.prCount})
		}
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].stars == sorted[j].stars {
				return sorted[i].name < sorted[j].name
			}
			return sorted[i].stars > sorted[j].stars
		})

		// 仓库区独占整行，卡片左右各留 32px。
		const maxRowWidth = 800 - 2*32
		chipLimit := min(topN, len(sorted))
		data.TopRepos = make([]RepoInfo, chipLimit)
		row := 0
		offset := 0
		for i := range chipLimit {
			displayName := truncateName(sorted[i].name, 25)
			// 等宽字体按每字符 9px 排版，SVG 的 textLength 固定仓库名宽度。
			nameWidth := utf8.RuneCountInString(displayName) * 9
			starsText := formatStars(sorted[i].stars)
			starsX := 12 + nameWidth + 12
			width := starsX + 20 + len(starsText)*9 + 12

			// 当前行放不下时换行（第一个 chip 除外）
			if i > 0 && offset+width > maxRowWidth {
				row++
				offset = 0
			}

			data.TopRepos[i] = RepoInfo{
				Name:      sorted[i].name,
				Label:     displayName,
				Stars:     sorted[i].stars,
				StarsText: starsText,
				StarsX:    starsX,
				PRCount:   sorted[i].count,
				Width:     width,
				Offset:    offset,
				Row:       row,
			}
			offset += width + 10
		}
		// 首行标签高 34px，上下各留 18px，后续行间距 10px。
		data.Height += 18 + 34 + row*44 + 18
	}

	tmpl := r.svgTemplate(style)
	if tmpl == nil {
		return r.RenderError("unknown_style")
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return r.RenderError("render_failed")
	}
	return buf.String()
}

func (r *Renderer) svgTemplate(style string) *texttemplate.Template {
	if tmpl := r.svgTemplates[style]; tmpl != nil {
		return tmpl
	}
	return r.svgTemplates["default"]
}

// RenderCardStatus 按徽章主题渲染加载、空数据或失败状态。
func (r *Renderer) RenderCardStatus(style, state string) string {
	switch state {
	case "loading":
		return r.renderMessage(style, "Loading PR data...", false)
	case "empty":
		return r.renderMessage(style, "No pull requests found", false)
	case "error":
		return r.renderMessage(style, "Data fetch failed, retry later", true)
	case "missing_username":
		return r.renderMessage(style, "Error: missing_username", true)
	default:
		return r.renderMessage(style, "...", false)
	}
}

// RenderPlaceholder 使用默认主题渲染占位 SVG。
func (r *Renderer) RenderPlaceholder(state string) string {
	return r.RenderCardStatus("default", state)
}

// RenderError 渲染错误 SVG
func (r *Renderer) RenderError(reason string) string {
	return r.renderMessage("default", "Error: "+reason, true)
}

func (r *Renderer) renderMessage(style, message string, failed bool) string {
	data := struct {
		Message string
		Failed  bool
	}{Message: message, Failed: failed}
	var buf bytes.Buffer
	tmpl := r.svgTemplate(style)
	if tmpl == nil || tmpl.ExecuteTemplate(&buf, "status.tmpl", data) != nil {
		return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="400" height="120">
  <text x="20" y="65" fill="#c53030">%s</text>
</svg>`, texttemplate.HTMLEscapeString(message))
	}
	return buf.String()
}

// HTMLTemplate 返回编译好的 HTML 模板实例
func (r *Renderer) HTMLTemplate() *htmltemplate.Template {
	return r.htmlTemplates
}

// StaticFS returns versioned frontend assets embedded in the application.
func (r *Renderer) StaticFS() fs.FS {
	return r.staticFiles
}
