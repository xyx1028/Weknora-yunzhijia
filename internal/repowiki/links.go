package repowiki

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// markdownLinkRe matches an inline markdown link: [text](target "optional title").
// Image links (![alt](...)) are matched too and skipped by the rewriter, since
// a generated diagram must keep pointing at its file.
var markdownLinkRe = regexp.MustCompile(`(!?)\[([^\]\n]*)\]\(([^()\s]+)(\s+"[^"]*")?\)`)

// LinkTargets tells the rewriter what a relative link may become.
type LinkTargets struct {
	// Page maps a document path relative to the generation output root (e.g.
	// "modules/task-scheduler.md") to the wiki slug it is published under.
	// Returning false leaves the link untouched, which is what keeps a link
	// to a page that was not generated from turning into a dead wiki link.
	Page func(relPath string) (string, bool)
	// Source maps a repository-relative file path to a GitLab permalink
	// pinned to the analysed commit. Returning false means the path is not
	// part of this checkout — a hallucinated path is left as written rather
	// than linked to a URL that 404s.
	Source func(relPath string) (string, bool)
}

// RewriteLinks converts the relative links of one generated document:
// document links become [[slug|text]] wiki links, and repository file links
// become absolute GitLab links pinned to the analysed commit. Everything else
// (absolute URLs, anchors, images, links inside fenced code) is preserved
// verbatim.
//
// selfRelPath is the document's own path, used to resolve its relative links.
func RewriteLinks(content, selfRelPath string, targets LinkTargets) string {
	var out strings.Builder
	out.Grow(len(content))
	inFence := false
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if isFenceLine(line) {
			inFence = !inFence
			out.WriteString(line)
		} else if inFence {
			out.WriteString(line)
		} else {
			out.WriteString(rewriteLine(line, selfRelPath, targets))
		}
		if i < len(lines)-1 {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func isFenceLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

func rewriteLine(line, selfRelPath string, targets LinkTargets) string {
	return markdownLinkRe.ReplaceAllStringFunc(line, func(match string) string {
		groups := markdownLinkRe.FindStringSubmatch(match)
		if len(groups) == 0 || groups[1] == "!" {
			return match
		}
		text, target := groups[2], groups[3]
		if skipLinkTarget(target) {
			return match
		}
		base, anchor := splitAnchor(target)
		if base == "" {
			return match
		}
		if strings.HasSuffix(strings.ToLower(base), ".md") {
			if targets.Page == nil {
				return match
			}
			rel, err := NormalizeRelPath(path.Join(path.Dir(selfRelPath), base))
			if err != nil {
				return match
			}
			slug, ok := targets.Page(rel)
			if !ok {
				return match
			}
			display := strings.TrimSpace(text)
			if display == "" {
				return "[[" + slug + "]]"
			}
			return "[[" + slug + "|" + display + "]]"
		}
		if targets.Source == nil {
			return match
		}
		rel, err := NormalizeRelPath(strings.TrimPrefix(base, "/"))
		if err != nil {
			return match
		}
		href, ok := targets.Source(rel)
		if !ok {
			return match
		}
		return "[" + text + "](" + href + anchor + ")"
	})
}

// skipLinkTarget reports targets the rewriter must not touch: absolute URLs,
// protocol-relative URLs, in-page anchors and already-made wiki links.
func skipLinkTarget(target string) bool {
	switch {
	case target == "":
		return true
	case strings.HasPrefix(target, "#"):
		return true
	case strings.HasPrefix(target, "//"):
		return true
	case strings.Contains(target, "://"):
		return true
	case strings.HasPrefix(strings.ToLower(target), "mailto:"):
		return true
	}
	return false
}

func splitAnchor(target string) (string, string) {
	if i := strings.IndexByte(target, '#'); i >= 0 {
		return target[:i], target[i:]
	}
	return target, ""
}

// SourceURL builds a GitLab permalink to a repository file at a fixed commit.
// Pinning to the commit (not the branch) is what keeps a generated reference
// pointing at the code the page was written from.
func SourceURL(projectWebURL, commit, relPath string) string {
	base := strings.TrimRight(strings.TrimSpace(projectWebURL), "/")
	if base == "" || strings.TrimSpace(commit) == "" || strings.TrimSpace(relPath) == "" {
		return ""
	}
	segments := strings.Split(strings.TrimPrefix(relPath, "/"), "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return fmt.Sprintf("%s/-/blob/%s/%s", base, url.PathEscape(commit), strings.Join(segments, "/"))
}

// SourceLink is one "view source" entry appended to a published page.
type SourceLink struct {
	Path string
	URL  string
}

// AppendSourceLinks appends a trailing section listing the repository files a
// page documents, each pinned to the analysed commit. Called with no links it
// returns the content unchanged, so a generator that reports no sources
// produces no empty section.
func AppendSourceLinks(content, heading string, links []SourceLink) string {
	if len(links) == 0 {
		return content
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(content, "\n"))
	b.WriteString("\n\n## ")
	b.WriteString(heading)
	b.WriteString("\n\n")
	for _, link := range links {
		if link.URL == "" {
			b.WriteString("- " + link.Path + "\n")
			continue
		}
		b.WriteString("- [" + link.Path + "](" + link.URL + ")\n")
	}
	return b.String()
}
