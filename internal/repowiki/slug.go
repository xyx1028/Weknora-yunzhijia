package repowiki

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
)

// slugMaxLen keeps the generated slug inside wiki_pages.slug (varchar 255)
// with room for the namespace and binding prefix.
const slugMaxLen = 180

// bindingPrefixLen is how many hex characters of the data source id hash go
// into the slug. 8 hex chars distinguish the bindings of one knowledge base
// while keeping the slug readable.
const bindingPrefixLen = 8

// PageSlug derives the stable wiki slug for one generated document.
//
// The slug is a function of the binding (data source id) and the normalized
// document path only, never of the title or the project display name: a module
// renamed in the UI, or a repository renamed in GitLab, must keep updating the
// same page instead of leaving a duplicate behind. Two bindings that analyse
// the same path get different slugs, so two repositories can publish into one
// knowledge base.
//
// Shape: "concept/repo-<8 hex of sha256(dataSourceID)>-<slugified path>".
func PageSlug(dataSourceID, relPath string) string {
	sum := sha256.Sum256([]byte(dataSourceID))
	binding := hex.EncodeToString(sum[:])[:bindingPrefixLen]

	rel := strings.TrimSpace(strings.ReplaceAll(relPath, "\\", "/"))
	rel = strings.TrimSuffix(rel, path.Ext(rel))
	body := slugifyPath(rel)
	if body == "" {
		// Nothing of the path survives slugification (a path written entirely
		// in Cyrillic, kana or hangul). Falling back to a constant would give
		// every such page the same slug, so they would overwrite each other;
		// the path hash keeps them distinct and still stable per path.
		body = "page-" + pathHash(rel)
	}
	slug := "concept/repo-" + binding + "-" + body
	if len(slug) > slugMaxLen {
		slug = strings.TrimRight(slug[:slugMaxLen], "-")
	}
	return slug
}

// pathHash is the short digest used to keep otherwise indistinguishable paths
// on separate pages.
func pathHash(rel string) string {
	sum := sha256.Sum256([]byte(rel))
	return hex.EncodeToString(sum[:])[:bindingPrefixLen]
}

// slugifyPath lowercases the path and keeps only slug-safe characters. Path
// separators collapse into hyphens so the slug keeps a single namespace
// segment ("concept/..."), matching the rest of the wiki.
func slugifyPath(rel string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(rel) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '/' || r == ' ' || r == '_' || r == '.' || r == '-':
			b.WriteByte('-')
		case r >= 0x4E00 && r <= 0x9FFF: // keep CJK, as the wiki slugs do
			b.WriteRune(r)
		}
	}
	out := b.String()
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	return strings.Trim(out, "-")
}
