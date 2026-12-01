package consultationai

import (
	"path"
	"strings"

	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
)

// compactFit removes only non-priority bodies until the same limits used by
// inputCheck are met. The caller commits delivery only after a successful call.
func compactFit(d, context Record, shown, bodies map[string]bool, budget any, remaining int, images []Record, extra string, config map[string]any, schema string, m *materials) string {
	build := func() string { return prompt(d, context, budget, remaining, images, extra) }
	full := build()
	settings := fleet.Object(config["intake"])
	chars, bytes := 524288, 1048576
	if v, ok := settings["maxInputChars"]; ok {
		chars = int(fleet.Number(v))
	}
	if v, ok := settings["maxInputBytes"]; ok {
		bytes = int(fleet.Number(v))
	}
	exceeds := func(s string) bool { s += "\n" + schema; return contract.UTF16Length(s) > chars || len(s) > bytes }
	if !exceeds(full) {
		return full
	}
	scope := fleet.Elements(fleet.Object(d["changeScope"])["paths"])
	reviewed := fleet.Elements(d["reviewedFiles"])
	method := acceptanceMethods(fleet.Text(d["body"]))
	protected := map[string]bool{}
	for _, doc := range m.evidence.documents {
		protected[documentKey(doc)] = true
	}
	for _, item := range m.handoff {
		protected[documentKey(item.doc)] = true
	}
	for _, item := range fleet.Elements(context["projects"]) {
		project := fleet.Object(item)
		docs := fleet.Elements(project["documents"])
		for i, item := range docs {
			doc, ok := item.(Document)
			if !ok || doc.Text == "" || doc.Path == "open-requests" || (m.rerequested[documentKey(doc)] || protected[documentKey(doc)]) || compactPriority(doc, fleet.Text(d["project"]), scope, reviewed, method) {
				continue
			}
			doc.Text = ""
			docs[i] = doc
			delete(shown, documentKey(doc))
			delete(bodies, doc.Project+":"+doc.Path)
			for _, candidate := range docs {
				other, ok := candidate.(Document)
				if ok && other.Path == doc.Path && other.Text != "" && shown[documentKey(other)] && bodyDocument(other) {
					bodies[doc.Project+":"+doc.Path] = true
					break
				}
			}
			full = build()
			if !exceeds(full) {
				return full
			}
		}
	}
	return full
}

func compactPriority(doc Document, project string, scope, reviewed []any, method string) bool {
	for _, values := range [][]any{scope, reviewed} {
		for _, value := range values {
			path := strings.TrimPrefix(reviewedFilePath(fleet.Text(value)), "./")
			if path == doc.Project+":"+doc.Path || (doc.Project == project && path == doc.Path) {
				return true
			}
		}
	}
	if doc.Path == "" {
		return false
	}
	if doc.Project == project && methodRelativePath(method, doc.Path) {
		return true
	}
	needle := doc.Path
	if doc.Project != project {
		needle = doc.Project + ":" + doc.Path
	}
	// Match a complete path token, not a substring of another path.
	for start := 0; start < len(method); {
		i := strings.Index(method[start:], needle)
		if i < 0 {
			break
		}
		i += start
		end := i + len(needle)
		pathChar := func(c byte) bool {
			return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./-", rune(c))
		}
		left := i == 0 || !pathChar(method[i-1])
		if !left && i >= 2 && method[i-2:i] == "./" && (i == 2 || !pathChar(method[i-3])) {
			left = true
		}
		if left && (end == len(method) || !pathChar(method[end])) {
			return true
		}
		start = end
	}
	return false
}

// Resolve file arguments against preceding cd commands within each method line.
// This only interprets paths; it never executes the supplied commands.
func methodRelativePath(method, target string) bool {
	for _, line := range strings.Split(method, "\n") {
		dir := "."
		for _, command := range strings.FieldsFunc(line, func(r rune) bool { return r == '&' || r == ';' || r == '|' }) {
			fields := strings.FieldsFunc(command, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./-", r))
			})
			if len(fields) >= 2 && fields[0] == "cd" {
				if !path.IsAbs(fields[1]) {
					dir = path.Join(dir, fields[1])
				}
				continue
			}
			for _, field := range fields {
				if !path.IsAbs(field) && path.Join(dir, field) == target {
					return true
				}
			}
		}
	}
	return false
}

func acceptanceMethods(body string) string {
	var methods []string
	section, fence, haveItem := false, byte(0), false
	fenceLen := 0
	item := ""
	flush := func() {
		if !haveItem {
			return
		}
		text := strings.SplitN(item, "→", 2)[0]
		if i := strings.Index(text, "確認:"); i >= 0 {
			methods = append(methods, text[i+len("確認:"):])
		} else if i := strings.Index(text, "確認："); i >= 0 {
			methods = append(methods, text[i+len("確認："):])
		}
		item, haveItem = "", false
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			c, n := trimmed[0], 0
			for n < len(trimmed) && trimmed[n] == c {
				n++
			}
			if n >= 3 {
				if fence == 0 {
					fence, fenceLen = c, n
				} else if c == fence && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
					fence = 0
				}
				continue
			}
		}
		if fence != 0 {
			continue
		}
		if h := acceptanceHeading.FindStringSubmatch(line); h != nil {
			if len(h[1]) <= 2 {
				flush()
				section = len(h[1]) == 2 && strings.TrimSpace(h[2]) == "受入条件"
			}
			continue
		}
		if !section {
			continue
		}
		if acceptanceBullet.MatchString(line) {
			flush()
			item = acceptanceBullet.ReplaceAllString(line, "")
			haveItem = true
		} else if haveItem && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			item += "\n" + trimmed
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(methods, "\n")
}
