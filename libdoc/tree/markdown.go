package tree

import (
	"os"
	"regexp"
	"strings"
)

// The document grammar. These patterns are the contract between a tree author
// and every reader: the CLI report, the review page and the API card all see the
// same reduction of the same markdown.

var (
	featureLine     = regexp.MustCompile(`(?im)^\s*\*\*Feature\*\*\s*:\s*(.+?)\s*$`)
	headingLine     = regexp.MustCompile(`(?m)^(#{1,6})\s+(\S.*?)\s*$`)
	splitMarkerLine = regexp.MustCompile(`(?im)^[ \t]*#[ \t]*(?:L[0-9]+[ \t]+)?split[ \t]*:[ \t]*(\S.*?)[ \t]*$`)
	goFenceOpen     = regexp.MustCompile("(?i)^```\\s*go(?:lang)?\\s*$")
	yamlFrontStart  = regexp.MustCompile(`(?s)^---\r?\n`)
)

// rootAPI reads DOCTEST.md's `api:` frontmatter.
func rootAPI(path string) (string, error) {
	raw, err := readOptional(path)
	if err != nil {
		return "", err
	}
	front, _ := splitYAMLFrontmatter(raw)
	return frontmatterValue(front, "api"), nil
}

// parseSetupMarkdown reduces SETUP.md to the split dimension and the prose a
// reader needs.
//
// Everything that is scaffolding — the # Scenario envelope, the **Feature**
// line, the Go code fence, YAML frontmatter and the split marker itself — is
// removed rather than shown: a reviewer reading the card already knows what the
// file is, and the code is not the scenario.
func parseSetupMarkdown(raw string) (split, setup string) {
	_, body := splitYAMLFrontmatter(raw)
	body = stripGoFences(body)
	body = dropHeadingSection(body, "Targeting")
	body = removeFeatureLine(body)
	body = dropScenarioHeading(body)
	split, body = takeSplitMarker(body)
	body = collapseEmptyFences(body)
	return split, strings.TrimSpace(body)
}

// parseAssertMarkdown reduces ASSERT.md to its explanation and expectation.
func parseAssertMarkdown(raw string) (explanation, expect string) {
	fm, body := splitYAMLFrontmatter(raw)
	explanation = frontmatterValue(fm, "explanation")
	body = stripGoFences(body)
	expect = strings.TrimSpace(extractHeadingSection(body, "Expected"))
	return explanation, expect
}

func splitYAMLFrontmatter(raw string) (front, body string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !yamlFrontStart.MatchString(raw) {
		return "", raw
	}
	rest := raw[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", raw
	}
	front = rest[:end]
	body = rest[end+len("\n---"):]
	body = strings.TrimPrefix(body, "\n")
	return front, body
}

func frontmatterValue(front, key string) string {
	lower := strings.ToLower(key) + ":"
	for _, line := range strings.Split(front, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), lower) {
			continue
		}
		_, val, ok := strings.Cut(line, ":")
		if !ok {
			return ""
		}
		return strings.TrimSpace(strings.Trim(val, `"'"`))
	}
	return ""
}

// stripGoFences drops Go blocks: the prose around them is what a reader sees.
func stripGoFences(md string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(md, "\n")
	var out []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if skipping {
			if trimmed == "```" {
				skipping = false
			}
			continue
		}
		if goFenceOpen.MatchString(trimmed) {
			skipping = true
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func dropHeadingSection(md, title string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	start, end := headingRange(md, title)
	if start < 0 {
		return md
	}
	return strings.TrimSpace(md[:start] + md[end:])
}

func removeFeatureLine(md string) string {
	return strings.TrimSpace(featureLine.ReplaceAllString(md, ""))
}

func dropScenarioHeading(md string) string {
	lines := strings.Split(md, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := headingLine.FindStringSubmatch(line)
		if len(m) < 3 || !strings.EqualFold(strings.TrimSpace(m[2]), "Scenario") {
			return strings.TrimSpace(md)
		}
		rest := append(append([]string{}, lines[:i]...), lines[i+1:]...)
		return strings.TrimSpace(strings.Join(rest, "\n"))
	}
	return strings.TrimSpace(md)
}

func takeSplitMarker(md string) (split, rest string) {
	loc := splitMarkerLine.FindStringSubmatchIndex(md)
	if loc == nil {
		return "", md
	}
	return splitDimension(md[loc[2]:loc[3]]), strings.TrimSpace(md[:loc[0]] + md[loc[1]:])
}

// splitDimension keeps the axis and drops the "= a | b" enumeration that follows
// it: the card shows what the level splits on, not every branch.
func splitDimension(marker string) string {
	dim := marker
	for _, sep := range []string{"=", "≠", "("} {
		if i := strings.Index(dim, sep); i >= 0 {
			dim = dim[:i]
		}
	}
	return strings.TrimSpace(dim)
}

func collapseEmptyFences(md string) string {
	lines := strings.Split(md, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "```" {
			out = append(out, lines[i])
			continue
		}
		closing := i + 1
		for closing < len(lines) && strings.TrimSpace(lines[closing]) != "```" {
			closing++
		}
		if closing >= len(lines) {
			out = append(out, lines[i])
			continue
		}
		if blankLines(lines[i+1 : closing]) {
			i = closing
			continue
		}
		out = append(out, lines[i:closing+1]...)
		i = closing
	}
	return strings.Join(out, "\n")
}

func extractHeadingSection(md, title string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	start, end := headingRange(md, title)
	if start < 0 {
		return ""
	}
	block := md[start:end]
	nl := strings.Index(block, "\n")
	if nl < 0 {
		return ""
	}
	return strings.TrimSpace(block[nl+1:])
}

func headingRange(md, title string) (start, end int) {
	locs := headingLine.FindAllStringSubmatchIndex(md, -1)
	start = -1
	end = len(md)
	want := strings.ToLower(strings.TrimSpace(title))
	for _, loc := range locs {
		head := strings.ToLower(strings.TrimSpace(md[loc[4]:loc[5]]))
		if start < 0 {
			if head == want {
				start = loc[0]
			}
			continue
		}
		end = loc[0]
		break
	}
	return start, end
}

func blankLines(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			return false
		}
	}
	return true
}

var _ = os.Getenv
