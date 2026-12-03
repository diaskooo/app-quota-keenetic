package web

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	cyrillic     = regexp.MustCompile(`[\p{Cyrillic}]`)
	jsLiteral    = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)
	htmlI18nText = regexp.MustCompile(`<[^>]*\sdata-i18n(?:\s[^>]*)?>([^<]*)<`)
	htmlI18nAria = regexp.MustCompile(`<[^>]*aria-label="([^"]*)"[^>]*\sdata-i18n-aria[\s>]`)
	placeholder  = regexp.MustCompile(`\{\d+\}`)
)

// enDictionary parses the EN object of ui/i18n.js (JSON between "const EN = {" and "};").
func enDictionary(t *testing.T) map[string]string {
	t.Helper()
	src, err := fs.ReadFile(UI(), "i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	const open = "\nconst EN = "
	start := strings.Index(s, open+"{")
	if start < 0 {
		t.Fatal(`i18n.js: no "const EN = {" at the start of a line`)
	}
	s = s[start+len(open):]
	end := strings.Index(s, "\n};")
	if end < 0 {
		t.Fatal(`i18n.js: EN does not end with "};"`)
	}
	var en map[string]string
	if err := json.Unmarshal([]byte(s[:end+2]), &en); err != nil {
		t.Fatalf("i18n.js: EN is not JSON: %v", err)
	}
	return en
}

// uiTexts returns the Russian texts of the page: single-quoted literals of app.js with Cyrillic in them and the
// data-i18n texts and aria-labels of index.html.
func uiTexts(t *testing.T) map[string]bool {
	t.Helper()
	app, err := fs.ReadFile(UI(), "app.js")
	if err != nil {
		t.Fatal(err)
	}
	index, err := fs.ReadFile(UI(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]bool{}
	for _, line := range strings.Split(string(app), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		for _, m := range jsLiteral.FindAllStringSubmatch(line, -1) {
			if cyrillic.MatchString(m[1]) {
				texts[strings.ReplaceAll(m[1], `\'`, `'`)] = true
			}
		}
	}
	for _, re := range []*regexp.Regexp{htmlI18nText, htmlI18nAria} {
		for _, m := range re.FindAllStringSubmatch(string(index), -1) {
			texts[m[1]] = true
		}
	}
	return texts
}

func TestEnglishCoversUI(t *testing.T) {
	en, texts := enDictionary(t), uiTexts(t)
	if len(texts) < 100 {
		t.Fatalf("found only %d UI texts: the extraction is broken", len(texts))
	}
	for k := range texts {
		v, ok := en[k]
		if !ok {
			t.Errorf("no English translation for %q", k)
			continue
		}
		want, got := placeholder.FindAllString(k, -1), placeholder.FindAllString(v, -1)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			t.Errorf("%q → %q: placeholders %v, want %v", k, v, got, want)
		}
		if cyrillic.MatchString(v) {
			t.Errorf("%q → %q: Cyrillic in the translation", k, v)
		}
	}
	for k := range en {
		if !texts[k] {
			t.Errorf("EN has %q, which the page does not use", k)
		}
	}
}

// A template literal with Cyrillic escapes TestEnglishCoversUI and would be shown in Russian to an English reader:
// texts with values go through tx('… {0}', x).
func TestNoUntranslatedTemplates(t *testing.T) {
	app, err := fs.ReadFile(UI(), "app.js")
	if err != nil {
		t.Fatal(err)
	}
	tpl := regexp.MustCompile("`[^`]*`")
	for i, line := range strings.Split(string(app), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		for _, m := range tpl.FindAllString(line, -1) {
			if cyrillic.MatchString(m) {
				t.Errorf("app.js:%d: Cyrillic in a template literal %s — use tx('… {0}', x)", i+1, m)
			}
		}
	}
}
