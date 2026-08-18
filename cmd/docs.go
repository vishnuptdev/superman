package main

// Office document text extraction, using only the standard library.
//
// pptx, docx and xlsx are ZIP archives containing XML. That means the text can
// be pulled out with archive/zip and a little XML walking - no third-party
// parser, no Python, nothing extra to install. Keeps superman a single binary.

import (
	"archive/zip"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ExtractDocument returns the readable text of a document.
func ExtractDocument(path string) (string, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".txt", ".md", ".csv", ".json", ".yaml", ".yml":
		b, err := os.ReadFile(path)
		return string(b), err
	case ".pptx":
		return extractPPTX(path)
	case ".docx":
		return extractDOCX(path)
	case ".xlsx":
		return extractXLSX(path)
	case ".pdf":
		return "", fmt.Errorf(
			"PDF text extraction is not built in.\n" +
				"    Open the PDF, Select All, paste into a .txt file, and point at that.\n" +
				"    (Or in Word: File > Save As > Plain Text.)")
	default:
		// Try as plain text; many files are.
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if !looksBinary(b) {
			return string(b), nil
		}
		return "", fmt.Errorf("don't know how to read %s - supported: pptx, docx, xlsx, txt, md",
			filepath.Ext(path))
	}
}

func looksBinary(b []byte) bool {
	n := len(b)
	if n > 2000 {
		n = 2000
	}
	for i := 0; i < n; i++ {
		if b[i] == 0 {
			return true
		}
	}
	return false
}

// xmlText pulls the character data out of any XML, keeping only the elements
// we care about. Far more robust than regex against real Office XML, which is
// full of formatting runs that split a sentence across many tags.
func xmlText(r io.Reader, textTags map[string]bool, breakTags map[string]bool) string {
	dec := xml.NewDecoder(r)
	var b strings.Builder
	capture := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if textTags[t.Name.Local] {
				capture = true
			}
			if breakTags[t.Name.Local] {
				b.WriteString("\n")
			}
		case xml.EndElement:
			if textTags[t.Name.Local] {
				capture = false
			}
		case xml.CharData:
			if capture {
				b.Write(t)
			}
		}
	}
	return b.String()
}

func extractPPTX(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", filepath.Base(path), err)
	}
	defer zr.Close()

	// Slides are ppt/slides/slide1.xml, slide2.xml ... and lexical sort puts
	// slide10 before slide2, so sort numerically to preserve deck order.
	type slide struct {
		n int
		f *zip.File
	}
	var slides []slide
	var notes []*zip.File

	for _, f := range zr.File {
		name := f.Name
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			num := name[len("ppt/slides/slide") : len(name)-4]
			slides = append(slides, slide{atoiSafe(num), f})
		}
		if strings.HasPrefix(name, "ppt/notesSlides/notesSlide") && strings.HasSuffix(name, ".xml") {
			notes = append(notes, f)
		}
	}
	if len(slides) == 0 {
		return "", fmt.Errorf("no slides found - is this really a .pptx?")
	}
	sort.Slice(slides, func(i, j int) bool { return slides[i].n < slides[j].n })

	textTags := map[string]bool{"t": true}
	breakTags := map[string]bool{"p": true, "br": true}

	var b strings.Builder
	for _, s := range slides {
		rc, err := s.f.Open()
		if err != nil {
			continue
		}
		txt := strings.TrimSpace(xmlText(rc, textTags, breakTags))
		rc.Close()
		if txt == "" {
			continue
		}
		fmt.Fprintf(&b, "\n--- Slide %d ---\n%s\n", s.n, collapseBlank(txt))
	}

	if len(notes) > 0 {
		var nb strings.Builder
		for _, f := range notes {
			rc, err := f.Open()
			if err != nil {
				continue
			}
			txt := strings.TrimSpace(xmlText(rc, textTags, breakTags))
			rc.Close()
			if txt != "" {
				nb.WriteString(collapseBlank(txt) + "\n")
			}
		}
		if nb.Len() > 0 {
			// Speaker notes often hold the real detail the slides only hint at.
			fmt.Fprintf(&b, "\n--- Speaker notes ---\n%s\n", nb.String())
		}
	}
	return b.String(), nil
}

func extractDOCX(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", filepath.Base(path), err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		txt := xmlText(rc,
			map[string]bool{"t": true},
			map[string]bool{"p": true, "br": true, "tr": true})
		return collapseBlank(txt), nil
	}
	return "", fmt.Errorf("no document.xml found - is this really a .docx?")
}

func extractXLSX(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", filepath.Base(path), err)
	}
	defer zr.Close()

	// Most xlsx text lives in a shared string table, referenced by index from
	// the sheets. Reading that table alone captures nearly all the content.
	for _, f := range zr.File {
		if f.Name != "xl/sharedStrings.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		txt := xmlText(rc,
			map[string]bool{"t": true},
			map[string]bool{"si": true})
		return collapseBlank(txt), nil
	}
	return "", fmt.Errorf("no text found in the workbook")
}

func collapseBlank(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func atoiSafe(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

const analysePrompt = `You are a senior engineer assessing a stakeholder document
against a real codebase.

The document below came from someone who is not going to read your code. Your
job is to translate what they are asking for into what it actually means for
this project, honestly - including the parts that are harder than they think.

Produce a report with these sections. Use plain language in the summary and
technical language everywhere else.

## 1. What is being asked
Each distinct ask, in one line. If the document is vague on something, say so
rather than inventing a requirement.

## 2. What already exists
For each ask: is it already built, partly built, or absent? Cite the actual
files and functions you were shown. If you cannot tell from the structure
given, say what you would need to see - do not guess.

## 3. Gap analysis
For each ask: what specifically has to be built or changed. Name files and
components.

## 4. Effort and order
Rough size for each item (S / M / L), what depends on what, and the sequence
you would actually do them in. Explain any ordering that is not obvious.

## 5. What will not work as described
The most valuable section. Where the document assumes something that does not
hold - a system that does not work that way, a constraint being overlooked, a
number that is unrealistic, a feature that conflicts with an existing one.
Be direct and specific. If nothing falls into this category, say so.

## 6. Risks
Technical risk, data risk, migration risk, anything that could go wrong in
production. Include what you would do about each.

## 7. Recommended approach
How you would actually deliver this, and what you would push back on or defer.

## 8. Questions to take back
The things you would need answered before starting. Maximum five, ordered by
how much they change the plan.

Rules:
- Ground every claim about the project in the files you were shown.
- Where you are inferring rather than reading, mark it "(inferred)".
- Do not pad. A short honest report beats a long confident one.

====================================================================
`

// cmdAnalyse turns a stakeholder document plus the codebase into one prompt.
//
// The local model deliberately has no role here. Judging feasibility, spotting
// what a deck gets wrong, and sequencing work is reasoning - the thing small
// models are worst at. Typing is what they are for.
func cmdAnalyse(args []string) {
	fs := flag.NewFlagSet("analyse", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	focus := fs.String("focus", "", "comma-separated files to include in detail")
	fs.Parse(args)

	if fs.NArg() == 0 {
		fmt.Println(`which document?  e.g.  superman analyse "C:\path\roadmap.pptx"`)
		os.Exit(2)
	}
	docPath := fs.Arg(0)
	root, _ := filepath.Abs(*project)

	fmt.Printf("reading %s ...\n", filepath.Base(docPath))
	docText, err := ExtractDocument(docPath)
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	if strings.TrimSpace(docText) == "" {
		fmt.Println("! no text found in that document (is it all images?)")
		os.Exit(1)
	}
	fmt.Printf("   extracted %d words\n", len(strings.Fields(docText)))

	rm, err := BuildRepoMap(root)
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	fmt.Printf("   project has %d files\n", len(rm.Files))

	var b strings.Builder
	b.WriteString(analysePrompt)
	fmt.Fprintf(&b, "DOCUMENT: %s\n\n%s\n\n", filepath.Base(docPath), docText)
	b.WriteString("====================================================================\n")
	fmt.Fprintf(&b, "PROJECT: %s\n\nCOMPLETE FILE LIST:\n%s\n", filepath.Base(root), rm.Summary(nil))

	// Pick files by matching the document's own vocabulary against the code.
	// The deck talks about features; the filenames usually echo them.
	var chosen []string
	if *focus != "" {
		for _, f := range strings.Split(*focus, ",") {
			if f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/")); f != "" {
				chosen = append(chosen, f)
			}
		}
	} else {
		chosen = rm.Grep(extractTerms(docText), 10)
	}

	if len(chosen) > 0 {
		b.WriteString("\nMOST RELEVANT CODE (declarations only):\n")
		for i, c := range chosen {
			if i >= 10 {
				break
			}
			content, err := ReadFileRel(root, c)
			if err != nil {
				continue
			}
			out := Outline(c, content)
			if out == "" {
				continue
			}
			if lines := strings.Split(out, "\n"); len(lines) > 40 {
				out = strings.Join(lines[:40], "\n") + "\n  ...[more]\n"
			}
			fmt.Fprintf(&b, "\n=== %s ===\n%s", c, out)
		}
	}

	for _, extra := range []string{"README.md", "requirements.txt", "pyproject.toml",
		"package.json", "go.mod", "docker-compose.yml"} {
		if c, err := ReadFileRel(root, extra); err == nil && len(c) < 6000 {
			fmt.Fprintf(&b, "\n=== %s ===\n%s\n", extra, c)
		}
	}

	b.WriteString("\nIf you need the contents of specific files before you can answer\n" +
		"section 2 honestly, list them and say so rather than guessing.\n")

	os.MkdirAll(filepath.Join(root, ".ai"), 0o755)
	out := filepath.Join(root, ".ai", "analysis-prompt.txt")
	os.WriteFile(out, []byte(b.String()), 0o644)
	copyToClipboard(b.String())

	fmt.Println()
	if len(chosen) > 0 {
		fmt.Println("Code included:")
		for i, c := range chosen {
			if i >= 10 {
				break
			}
			fmt.Println("   ", c)
		}
	}
	fmt.Println()
	fmt.Println("Prompt written to .ai\\analysis-prompt.txt (and copied to your clipboard).")
	fmt.Printf("Roughly %d tokens.\n\n", len(b.String())/4)
	fmt.Println("Paste it into Claude Code. You will get the full report back.")
	fmt.Println("Then turn each item into a task:")
	fmt.Println("   superman plan --file <the file> \"<the specific change>\"")
}
