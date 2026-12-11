// Command sitegen writes the static pages of roundhouse.drk1rd.com into
// site/: the documentation (from docs/*.md), the guides and comparisons
// (from tools/sitegen/pages/*.md), a 404 page, sitemap.xml, llms.txt and
// llms-full.txt. Everything it writes is plain HTML in folders with an
// index.html, so site/ can be served as it is, with no build step.
//
// Run it from the repository root or from tools/sitegen:
//
//	go run ./tools/sitegen    (or: cd tools/sitegen && go run .)
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const (
	siteURL = "https://roundhouse.drk1rd.com"
	repoURL = "https://github.com/drk1rd/roundhouse"
)

// Page is one generated page.
type Page struct {
	Path        string // URL path, "/docs/configuration/"
	Title       string // <title>
	H1          string // shown heading, for breadcrumbs and lists
	Description string
	Section     string // docs, guides, compare
	Body        template.HTML
	TOC         [][2]string // id, text
	Source      string      // repo path of the source, for "edit this page"
	Markdown    string      // source, for llms-full.txt
	Order       int
	Group       string
	Modified    string
	Prev, Next  *Page
	Crumbs      []Crumb
	JSONLD      template.JS
	Hub         bool
	Noindex     bool
}

type Crumb struct{ Name, Path string }

// Doc metadata: the order, the sidebar group, and a title and description
// written for search results.
var docMeta = map[string]struct {
	order       int
	group       string
	title, desc string
}{
	"deployment":    {1, "Get started", "Deploy Roundhouse: Docker, binaries, Kubernetes and Helm", "Run the Roundhouse LLM gateway with Docker Compose, a signed binary, the container image or the Helm chart, behind a proxy, and as several instances."},
	"configuration": {2, "Get started", "Configuration reference for the Roundhouse LLM gateway", "Every setting of the Roundhouse LLM gateway and its default: providers, models and failover, application keys, budgets, guardrails, caching, SSO and the audit log."},
	"providers":     {3, "Get started", "LLM providers: OpenAI, Anthropic, Azure, Bedrock, Vertex AI and more", "Connect OpenAI, Anthropic, Azure OpenAI, Bedrock, Vertex AI, OpenRouter, Ollama and vLLM to Roundhouse, translate between formats, and run Claude Code."},
	"migrating":     {4, "Get started", "Move services onto an LLM gateway without code changes", "Switch existing services to the Roundhouse LLM gateway one at a time, keep today's model names, and move from the LiteLLM proxy or direct OpenRouter use."},
	"api":           {5, "Use it", "API reference: OpenAI- and Anthropic-compatible endpoints", "The Roundhouse API: chat completions, messages, responses, embeddings, images, audio, files and batches, gateway headers, errors, and the admin API."},
	"mcp":           {6, "Use it", "MCP gateway: one endpoint for every MCP server", "Put MCP servers behind Roundhouse: one Streamable HTTP endpoint, tools named server__tool, per-application tool access, and every call recorded."},
	"prompts":       {7, "Use it", "Prompt templates, canary releases and shadow traffic", "Version prompt templates in Roundhouse, roll new versions out to a share of traffic, mirror requests to a candidate model and record outcome feedback."},
	"operations":    {8, "Use it", "Operating Roundhouse: console, metrics, alerts and tracing", "Run the Roundhouse LLM gateway in production: the console, Prometheus metrics, spend and failure alerts, OpenTelemetry tracing, and what to do in an outage."},
	"architecture":  {9, "How it works", "LLM gateway architecture: routing strategies and failover rules", "How a request moves through Roundhouse: routing strategies, failover for each kind of provider error, circuit breakers, retry budgets and hedged requests."},
	"benchmarks":    {10, "How it works", "LLM gateway benchmarks: measured overhead", "How much latency Roundhouse adds, measured with a reproducible harness that can be pointed at any LLM gateway for a fair comparison."},
	"roadmap":       {11, "How it works", "Roadmap: what comes next for Roundhouse", "What is planned next for Roundhouse, the open-source LLM gateway written in Go, and how to suggest a feature or follow its progress on GitHub."},
}

var (
	root    string
	version string
	md      goldmark.Markdown
)

func main() {
	log.SetFlags(0)
	root = findRoot()
	home := read("site/index.html")
	version = must1(regexp.MustCompile(`"softwareVersion":"([^"]+)"`), home)

	md = goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID(), parser.WithASTTransformers(util.Prioritized(linkFixer{}, 100))),
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)

	cmp := parseCompare(home)
	var docs, guides, compares []*Page

	files, _ := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	for _, f := range files {
		slug := strings.TrimSuffix(filepath.Base(f), ".md")
		m, ok := docMeta[slug]
		if !ok {
			log.Fatalf("docs/%s.md has no entry in docMeta", slug)
		}
		src := read("docs/" + slug + ".md")
		p := &Page{Path: "/docs/" + slug + "/", Section: "docs", Source: "docs/" + slug + ".md", Markdown: src, Order: m.order, Group: m.group, Title: m.title, Description: m.desc}
		render(p, src, cmp)
		docs = append(docs, p)
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Order < docs[j].Order })
	for i, p := range docs {
		if i > 0 {
			p.Prev = docs[i-1]
		}
		if i < len(docs)-1 {
			p.Next = docs[i+1]
		}
	}

	pfiles, _ := filepath.Glob(filepath.Join(root, "tools/sitegen/pages", "*.md"))
	for _, f := range pfiles {
		fm, body := frontMatter(read(rel(f)))
		p := &Page{Path: fm["path"], Title: fm["title"], Description: fm["description"], Section: fm["section"], Source: rel(f), Markdown: body, Hub: fm["hub"] == "true"}
		fmt.Sscan(fm["order"], &p.Order)
		render(p, body, cmp)
		switch p.Section {
		case "guides":
			guides = append(guides, p)
		case "compare":
			compares = append(compares, p)
		default:
			log.Fatalf("%s: unknown section %q", f, p.Section)
		}
	}
	byOrder := func(ps []*Page) { sort.Slice(ps, func(i, j int) bool { return ps[i].Order < ps[j].Order }) }
	byOrder(guides)
	byOrder(compares)

	docsHub := &Page{Path: "/docs/", Section: "docs", Hub: true, H1: "Documentation",
		Title:       "Roundhouse documentation: the open-source LLM gateway",
		Description: "Documentation for Roundhouse, the open-source LLM gateway written in Go: deployment, configuration, providers, the API, the MCP gateway, operations and architecture."}
	docsHub.Body = "<h1>Documentation</h1>" + hubList("Roundhouse is one Go binary on Postgres. Start with deployment, then the configuration reference.", docs, true)

	leaves := func(ps []*Page) []*Page {
		var out []*Page
		for _, p := range ps {
			if !p.Hub {
				out = append(out, p)
			}
		}
		return out
	}
	sections := map[string][]*Page{"docs": docs, "guides": leaves(guides), "compare": leaves(compares)}
	for _, p := range append(append([]*Page{}, guides...), compares...) {
		for k, ps := range sections {
			p.Body = template.HTML(strings.ReplaceAll(string(p.Body), "<!--list:"+k+"-->", string(hubList("", ps, false))))
		}
	}
	all := append([]*Page{docsHub}, docs...)
	all = append(all, guides...)
	all = append(all, compares...)

	dates := loadDates()
	today := time.Now().UTC().Format("2006-01-02")
	for _, p := range all {
		p.Crumbs = crumbs(p, sections)
		h := sha256.Sum256([]byte(p.Title + p.Description + string(p.Body)))
		key := hex.EncodeToString(h[:8])
		if d, ok := dates[p.Path]; ok && d[0] == key {
			p.Modified = d[1]
		} else {
			p.Modified = today
			dates[p.Path] = [2]string{key, today}
		}
		p.JSONLD = jsonLD(p)
	}
	hh := sha256.Sum256([]byte(home))
	hk := hex.EncodeToString(hh[:8])
	if d, ok := dates["/"]; !ok || d[0] != hk {
		dates["/"] = [2]string{hk, today}
	}

	for _, p := range all {
		write(p.Path, page(p, docs))
	}
	nf := &Page{Path: "/404.html", Title: "Page not found | Roundhouse", H1: "Page not found", Noindex: true, Description: "This page does not exist.",
		Body: template.HTML(`<h1>Not on this track.</h1><p>The page you asked for does not exist. Try the <a href="/">home page</a>, the <a href="/docs/">documentation</a>, the <a href="/guides/">guides</a> or the <a href="/compare/">comparisons</a>.</p>`)}
	writeFile("site/404.html", page(nf, docs))

	writeSitemap(all, dates)
	saveDates(dates)
	writeLLMs(docs, sections)
	fmt.Printf("sitegen: %d pages written to site/\n", len(all)+1)
}

// render turns markdown into the page body, its table of contents and title.
func render(p *Page, src string, cmp compareData) {
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		log.Fatal(err)
	}
	out := buf.String()
	// Wide tables scroll inside their own box.
	out = strings.ReplaceAll(out, "<table>", `<div class="tw"><table>`)
	out = strings.ReplaceAll(out, "</table>", "</table></div>")
	out = regexp.MustCompile(`<p>\{\{compare ([a-z ]+)\}\}</p>`).ReplaceAllStringFunc(out, func(s string) string {
		return cmp.table(strings.Fields(s[len("<p>{{compare ") : len(s)-len("}}</p>")]))
	})
	out = regexp.MustCompile(`<p>\{\{list (docs|guides|compare)\}\}</p>`).ReplaceAllString(out, `<!--list:$1-->`)
	if m := regexp.MustCompile(`<h1[^>]*>(.*?)</h1>`).FindStringSubmatch(out); m != nil {
		p.H1 = stripTags(m[1])
	}
	re := regexp.MustCompile(`<h([23]) id="([^"]+)">(.*?)</h[23]>`)
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		if m[1] == "2" {
			p.TOC = append(p.TOC, [2]string{m[2], stripTags(m[3])})
		}
	}
	out = re.ReplaceAllString(out, `<h$1 id="$2">$3<a class="anchor" href="#$2" aria-label="Link to this section">#</a></h$1>`)
	p.Body = template.HTML(out)
}

// linkFixer points links between docs at the site's pages, and other
// repository paths at GitHub.
type linkFixer struct{}

func (linkFixer) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	docRe := regexp.MustCompile(`^(?:\./|\.\./docs/|docs/|/docs/)?([a-z0-9-]+)\.md(#.*)?$`)
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		l, ok := n.(*ast.Link)
		if !entering || !ok {
			return ast.WalkContinue, nil
		}
		d := string(l.Destination)
		switch {
		case strings.HasPrefix(d, "http"), strings.HasPrefix(d, "#"), strings.HasPrefix(d, "/"), strings.HasPrefix(d, "mailto:"):
		case docRe.MatchString(d) && docMeta[docRe.FindStringSubmatch(d)[1]].order > 0:
			m := docRe.FindStringSubmatch(d)
			d = "/docs/" + m[1] + "/" + m[2]
		default:
			d = repoURL + "/blob/main/" + filepath.Clean(strings.TrimPrefix(d, "../"))
		}
		l.Destination = []byte(d)
		return ast.WalkContinue, nil
	})
}

// compareData is the comparison table on the home page, the one source for
// every comparison on the site.
type compareData struct {
	cols []string
	rows []struct {
		name  string
		cells [][2]string // class, text
	}
}

func parseCompare(home string) compareData {
	var c compareData
	tbl := must1(regexp.MustCompile(`(?s)<table class="cmp">(.*?)</table>`), home)
	for _, m := range regexp.MustCompile(`<th scope="col"[^>]*>(.*?)</th>`).FindAllStringSubmatch(tbl, -1) {
		c.cols = append(c.cols, m[1])
	}
	cell := regexp.MustCompile(`<td class="c (\w)">(?:<i></i>)?(.*?)</td>`)
	for _, m := range regexp.MustCompile(`<tr><th scope="row">(.*?)</th>(.*?)</tr>`).FindAllStringSubmatch(tbl, -1) {
		r := struct {
			name  string
			cells [][2]string
		}{name: m[1]}
		for _, cm := range cell.FindAllStringSubmatch(m[2], -1) {
			r.cells = append(r.cells, [2]string{cm[1], cm[2]})
		}
		c.rows = append(c.rows, r)
	}
	if len(c.cols) < 3 || len(c.rows) < 5 {
		log.Fatal("could not read the comparison table on the home page")
	}
	return c
}

// table renders Roundhouse against the named gateways, or all of them.
func (c compareData) table(names []string) string {
	idx := []int{1}
	for i, col := range c.cols {
		if i < 2 {
			continue
		}
		for _, n := range names {
			if n == "all" || strings.HasPrefix(strings.ToLower(col), n) {
				idx = append(idx, i)
			}
		}
	}
	var b strings.Builder
	b.WriteString(`<div class="cmpwrap" tabindex="0" role="region" aria-label="Comparison table"><table class="cmp"><thead><tr><th scope="col"><span class="vh">Feature</span></th>`)
	for _, i := range idx {
		cls := ""
		if i == 1 {
			cls = ` class="us"`
		}
		fmt.Fprintf(&b, `<th scope="col"%s>%s</th>`, cls, c.cols[i])
	}
	b.WriteString(`</tr></thead><tbody>`)
	for _, r := range c.rows {
		fmt.Fprintf(&b, `<tr><th scope="row">%s</th>`, r.name)
		for _, i := range idx {
			if i-1 < len(r.cells) {
				cl := r.cells[i-1]
				dot := "<i></i>"
				if cl[0] == "t" {
					dot = ""
				}
				fmt.Fprintf(&b, `<td class="c %s">%s%s</td>`, cl[0], dot, cl[1])
			}
		}
		b.WriteString(`</tr>`)
	}
	b.WriteString(`</tbody></table></div><p class="note"><span class="c f"><i></i>Free</span> in the open-source version. <span class="c p"><i></i>Paid tier</span>: an enterprise or hosted plan. <span class="c h"><i></i>Partly free</span>: some of it is paid. <span class="c n"><i></i>Not found</span> in the public documentation, which does not mean it cannot be done. Compiled from each project's documentation and pricing pages in December 2026. Something out of date? <a href="` + repoURL + `/issues/new?title=Comparison%20correction">Tell us</a>.</p>`)
	return b.String()
}

func hubList(intro string, ps []*Page, grouped bool) template.HTML {
	var b strings.Builder
	if intro != "" {
		fmt.Fprintf(&b, `<p class="lede">%s</p>`, intro)
	}
	group := ""
	for _, p := range ps {
		if grouped && p.Group != group {
			if group != "" {
				b.WriteString(`</div>`)
			}
			group = p.Group
			fmt.Fprintf(&b, `<h2 id="%s">%s</h2><div class="cards">`, slugify(group), html.EscapeString(group))
		} else if !grouped && group == "" {
			group = "-"
			b.WriteString(`<div class="cards">`)
		}
		fmt.Fprintf(&b, `<a class="card" href="%s"><b>%s</b><span>%s</span></a>`, p.Path, html.EscapeString(p.H1), html.EscapeString(p.Description))
	}
	b.WriteString(`</div>`)
	return template.HTML(b.String())
}

func crumbs(p *Page, sections map[string][]*Page) []Crumb {
	names := map[string]string{"docs": "Docs", "guides": "Guides", "compare": "Compare"}
	c := []Crumb{{"Roundhouse", "/"}}
	if p.Hub {
		return append(c, Crumb{names[p.Section], p.Path})
	}
	c = append(c, Crumb{names[p.Section], "/" + p.Section + "/"})
	return append(c, Crumb{p.H1, p.Path})
}

func jsonLD(p *Page) template.JS {
	var items []map[string]any
	for i, c := range p.Crumbs {
		items = append(items, map[string]any{"@type": "ListItem", "position": i + 1, "name": c.Name, "item": siteURL + c.Path})
	}
	publisher := map[string]any{"@type": "Organization", "name": "Roundhouse", "url": siteURL + "/", "logo": siteURL + "/icon-512.png"}
	main := map[string]any{
		"@context": "https://schema.org", "headline": p.H1, "name": p.Title, "description": p.Description,
		"url": siteURL + p.Path, "dateModified": p.Modified, "inLanguage": "en",
		"publisher": publisher, "author": publisher,
		"image":    siteURL + "/assets/og.png",
		"isPartOf": map[string]any{"@type": "WebSite", "name": "Roundhouse", "url": siteURL + "/"},
		"about":    map[string]any{"@type": "SoftwareApplication", "name": "Roundhouse", "applicationCategory": "DeveloperApplication", "operatingSystem": "Linux, macOS, Windows", "url": siteURL + "/"},
	}
	switch {
	case p.Hub:
		main["@type"] = "CollectionPage"
		delete(main, "headline")
	case p.Section == "docs":
		main["@type"] = "TechArticle"
	default:
		main["@type"] = "Article"
	}
	graph := []any{main, map[string]any{"@context": "https://schema.org", "@type": "BreadcrumbList", "itemListElement": items}}
	b, _ := json.Marshal(graph)
	return template.JS(b)
}

var tpl = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.P.Title}}</title>
<meta name="description" content="{{.P.Description}}">
{{if .P.Noindex}}<meta name="robots" content="noindex">{{else}}<link rel="canonical" href="{{.Site}}{{.P.Path}}">
<meta name="robots" content="index, follow, max-image-preview:large">{{end}}
<meta property="og:type" content="article">
<meta property="og:site_name" content="Roundhouse">
<meta property="og:title" content="{{.P.Title}}">
<meta property="og:description" content="{{.P.Description}}">
<meta property="og:url" content="{{.Site}}{{.P.Path}}">
<meta property="og:image" content="{{.Site}}/assets/og.png">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta name="twitter:card" content="summary_large_image">
<meta name="twitter:title" content="{{.P.Title}}">
<meta name="twitter:description" content="{{.P.Description}}">
<meta name="twitter:image" content="{{.Site}}/assets/og.png">
<meta name="theme-color" content="#0b0d0f">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<link rel="icon" href="/favicon.ico" sizes="32x32">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
<link rel="manifest" href="/site.webmanifest">
<link rel="alternate" type="text/plain" href="/llms.txt" title="llms.txt">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Inter+Tight:wght@600;700&family=Inter:wght@400;500;600&family=JetBrains+Mono:wght@400;500&display=swap" rel="stylesheet">
<link rel="stylesheet" href="/assets/page.css">
{{if not .P.Noindex}}<script type="application/ld+json">{{.P.JSONLD}}</script>{{end}}
<script>try{const t=localStorage.getItem('theme');if(t)document.documentElement.dataset.theme=t}catch(e){}</script>
</head>
<body>
<a class="skip" href="#main">Skip to content</a>
<div class="hd" id="hd"><header>
  <a class="mark" href="/"><svg viewBox="0 0 32 32" aria-hidden="true"><circle cx="15" cy="16" r="10.5" fill="none" stroke="currentColor" stroke-width="3"/><circle cx="25.5" cy="16" r="3.6" fill="#e8251a"/></svg><span class="wm">Roundhouse</span></a>
  <nav aria-label="Site"><a href="/docs/"{{if eq .P.Section "docs"}} aria-current="true"{{end}}>Docs</a><a href="/guides/"{{if eq .P.Section "guides"}} aria-current="true"{{end}}>Guides</a><a href="/compare/"{{if eq .P.Section "compare"}} aria-current="true"{{end}}>Compare</a><a href="{{.Repo}}">GitHub</a></nav>
  <span class="spacer"></span>
  <a class="rel" href="{{.Repo}}/releases/tag/v{{.Version}}">v{{.Version}}</a>
  <button class="theme" id="theme" type="button" aria-label="Switch between light and dark"><svg viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M8 1.5a6.5 6.5 0 0 1 0 13z" fill="currentColor"/></svg></button>
</header></div>
<div class="wrap{{if eq .P.Section "docs"}} withside{{end}}{{if .P.TOC}} withtoc{{end}}">
{{if eq .P.Section "docs"}}<aside class="side"><nav aria-label="Documentation">{{.Side}}</nav></aside>{{end}}
<main id="main">
{{if .P.Crumbs}}<nav class="crumbs" aria-label="Breadcrumb">{{range $i, $c := .P.Crumbs}}{{if $i}}<span aria-hidden="true">/</span>{{end}}<a href="{{$c.Path}}">{{$c.Name}}</a>{{end}}</nav>{{end}}
<article class="prose">
{{.P.Body}}
</article>
{{if or .P.Prev .P.Next}}<nav class="pn" aria-label="Previous and next">{{with .P.Prev}}<a class="prev" href="{{.Path}}"><span>Previous</span>{{.H1}}</a>{{end}}{{with .P.Next}}<a class="next" href="{{.Path}}"><span>Next</span>{{.H1}}</a>{{end}}</nav>{{end}}
{{if and .P.Source (not .P.Hub)}}<p class="meta">Updated {{.P.Modified}} · <a href="{{.Repo}}/blob/main/{{.P.Source}}">Edit this page on GitHub</a></p>{{end}}
</main>
{{if .P.TOC}}<aside class="toc"><b>On this page</b><nav aria-label="On this page">{{range .P.TOC}}<a href="#{{index . 0}}">{{index . 1}}</a>{{end}}</nav></aside>{{end}}
</div>
<footer class="ft"><div class="in">
  <div><a class="mark" href="/"><svg viewBox="0 0 32 32" aria-hidden="true"><circle cx="15" cy="16" r="10.5" fill="none" stroke="currentColor" stroke-width="3"/><circle cx="25.5" cy="16" r="3.6" fill="#e8251a"/></svg>Roundhouse</a><p>The open-source LLM gateway, written in Go. Apache-2.0, with nothing held back for a paid tier.</p></div>
  <div><b>Docs</b><a href="/docs/deployment/">Deployment</a><a href="/docs/configuration/">Configuration</a><a href="/docs/providers/">Providers</a><a href="/docs/api/">API</a><a href="/docs/mcp/">MCP gateway</a></div>
  <div><b>Guides</b><a href="/guides/claude-code/">Claude Code through a gateway</a><a href="/guides/llm-failover/">LLM failover</a><a href="/guides/cost-tracking/">Cost tracking and budgets</a><a href="/guides/self-hosted-models/">Ollama and vLLM</a></div>
  <div><b>Compare</b><a href="/compare/litellm/">LiteLLM alternative</a><a href="/compare/portkey/">Portkey alternative</a><a href="/compare/bifrost/">Bifrost alternative</a><a href="/compare/kong/">Kong AI Gateway alternative</a></div>
  <div><b>Project</b><a href="{{.Repo}}">GitHub</a><a href="{{.Repo}}/releases">Releases</a><a href="{{.Repo}}/blob/main/CHANGELOG.md">Changelog</a><a href="{{.Repo}}/blob/main/SECURITY.md">Security</a></div>
</div></footer>
<script>
{const hd=document.getElementById('hd'),root=document.documentElement
const s=()=>hd.classList.toggle('scrolled',scrollY>8);addEventListener('scroll',s,{passive:true});s()
document.getElementById('theme').addEventListener('click',()=>{const d=root.dataset.theme?root.dataset.theme==='dark':matchMedia('(prefers-color-scheme: dark)').matches;root.dataset.theme=d?'light':'dark';try{localStorage.setItem('theme',root.dataset.theme)}catch(e){}})
document.querySelectorAll('.prose pre').forEach(p=>{const b=document.createElement('button');b.className='copy';b.type='button';b.textContent='Copy';b.onclick=()=>navigator.clipboard.writeText(p.innerText).then(()=>{b.textContent='Copied';setTimeout(()=>b.textContent='Copy',1500)});p.append(b)})}
</script>
</body>
</html>
`))

func page(p *Page, docs []*Page) []byte {
	var side strings.Builder
	group := ""
	for _, d := range docs {
		if d.Group != group {
			group = d.Group
			fmt.Fprintf(&side, `<b>%s</b>`, html.EscapeString(group))
		}
		cur := ""
		if d.Path == p.Path {
			cur = ` aria-current="page"`
		}
		fmt.Fprintf(&side, `<a href="%s"%s>%s</a>`, d.Path, cur, html.EscapeString(d.H1))
	}
	var b bytes.Buffer
	err := tpl.Execute(&b, map[string]any{"P": p, "Site": siteURL, "Repo": repoURL, "Version": version, "Side": template.HTML(side.String())})
	if err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func writeSitemap(all []*Page, dates map[string][2]string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	fmt.Fprintf(&b, "  <url><loc>%s/</loc><lastmod>%s</lastmod></url>\n", siteURL, dates["/"][1])
	for _, p := range all {
		fmt.Fprintf(&b, "  <url><loc>%s%s</loc><lastmod>%s</lastmod></url>\n", siteURL, p.Path, p.Modified)
	}
	b.WriteString("</urlset>\n")
	writeFile("site/sitemap.xml", []byte(b.String()))
}

func writeLLMs(docs []*Page, sections map[string][]*Page) {
	var b strings.Builder
	b.WriteString("# Roundhouse\n\n> Roundhouse is an open-source (Apache-2.0), self-hosted LLM gateway written in Go. Applications call one OpenAI- or Anthropic-compatible endpoint; Roundhouse holds the provider keys, fails over between keys, models and providers, enforces per-application keys, limits and budgets, and records usage and cost. It also includes an MCP gateway, guardrails, a semantic cache, single sign-on with roles and an audit log, with no paid tier.\n\n")
	fmt.Fprintf(&b, "Current release: v%s. Source: %s. Container image: ghcr.io/drk1rd/roundhouse. Helm chart: oci://ghcr.io/drk1rd/charts/roundhouse.\n\n", version, repoURL)
	list := func(h string, ps []*Page) {
		fmt.Fprintf(&b, "## %s\n\n", h)
		for _, p := range ps {
			fmt.Fprintf(&b, "- [%s](%s%s): %s\n", p.H1, siteURL, p.Path, p.Description)
		}
		b.WriteString("\n")
	}
	list("Docs", docs)
	list("Guides", sections["guides"])
	list("Comparisons", sections["compare"])
	fmt.Fprintf(&b, "## Optional\n\n- [Full documentation in one file](%s/llms-full.txt)\n- [README](%s/blob/main/README.md)\n- [Changelog](%s/blob/main/CHANGELOG.md)\n", siteURL, repoURL, repoURL)
	writeFile("site/llms.txt", []byte(b.String()))

	var f strings.Builder
	f.WriteString("# Roundhouse documentation\n\nThe complete documentation of Roundhouse, the open-source LLM gateway written in Go, in one file. Each page is also at " + siteURL + "/docs/.\n\n")
	for _, p := range append(append(append([]*Page{}, docs...), sections["guides"]...), sections["compare"]...) {
		fmt.Fprintf(&f, "\n---\nSource: %s%s\n\n%s\n", siteURL, p.Path, strings.TrimSpace(regexp.MustCompile(`\{\{compare [a-z ]+\}\}`).ReplaceAllString(p.Markdown, "(Comparison table: see "+siteURL+p.Path+")")))
	}
	writeFile("site/llms-full.txt", []byte(f.String()))
}

// Dates: a page's lastmod moves only when its content changes, so running
// the generator again, here or in CI, writes the same files.
func loadDates() map[string][2]string {
	d := map[string][2]string{}
	if b, err := os.ReadFile(filepath.Join(root, "tools/sitegen/dates.json")); err == nil {
		_ = json.Unmarshal(b, &d)
	}
	return d
}

func saveDates(d map[string][2]string) {
	b, _ := json.MarshalIndent(d, "", "  ")
	writeFile("tools/sitegen/dates.json", append(b, '\n'))
}

func frontMatter(s string) (map[string]string, string) {
	m := map[string]string{}
	if !strings.HasPrefix(s, "---\n") {
		return m, s
	}
	end := strings.Index(s[4:], "\n---\n")
	for _, line := range strings.Split(s[4:4+end], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m, s[4+end+5:]
}

func findRoot() string {
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "site", "index.html")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			log.Fatal("run sitegen inside the roundhouse repository")
		}
		dir = parent
	}
}

func read(p string) string {
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		log.Fatal(err)
	}
	return string(b)
}

func rel(p string) string { r, _ := filepath.Rel(root, p); return filepath.ToSlash(r) }

func write(urlPath string, b []byte) {
	writeFile(filepath.Join("site", urlPath, "index.html"), b)
}

func writeFile(p string, b []byte) {
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil { //nolint:gosec // public web pages
		log.Fatal(err)
	}
}

func must1(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if m == nil {
		log.Fatalf("no match for %s", re)
	}
	return m[1]
}

func stripTags(s string) string {
	return html.UnescapeString(strings.TrimSpace(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(s, "")))
}

func slugify(s string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(s), "-"), "-")
}
