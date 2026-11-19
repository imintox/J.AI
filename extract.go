package main

// Reads the text out of uploaded documents (Word, Excel, PowerPoint, OpenDocument, EPUB, RTF)
// so any model can work with them. PDFs are read in the app window; plain text needs no help.

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

//go:embed assets/lib/pdf.min.mjs assets/lib/pdf.worker.min.mjs
var libFS embed.FS

func libHandler(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.URL.Path)
	b, err := libFS.ReadFile("assets/lib/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.Write(b)
}

const (
	maxUpload  = 40 << 20
	maxEntry   = 60 << 20 // per file inside an archive, after decompression
	maxExtract = 2 << 20  // characters of text returned
)

func extractHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxUpload+1))
	if err != nil || len(data) > maxUpload {
		writeJSON(w, map[string]any{"error": "That file is too big (40 MB at most)."})
		return
	}
	text, err := extractText(r.URL.Query().Get("name"), data)
	if err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	if len(text) > maxExtract {
		text = text[:maxExtract]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	writeJSON(w, map[string]any{"text": text})
}

var (
	reXMLTag = regexp.MustCompile(`<[^>]*>`)
	reBlank  = regexp.MustCompile(`\n{3,}`)
	reRtfHex = regexp.MustCompile(`\\'([0-9a-fA-F]{2})`)
	reRtfUni = regexp.MustCompile(`\\u(-?\d+)\??`)
	reRtfCtl = regexp.MustCompile(`\\[a-zA-Z]+-?\d* ?|\\[^a-zA-Z]|[{}]`)
	reRtfGrp = regexp.MustCompile(`\{\\\*?\\?(fonttbl|colortbl|stylesheet|info|pict|generator|themedata|datastore|latentstyles|xmlnstbl|listtable|listoverridetable|rsidtbl)[^{}]*(\{[^{}]*(\{[^{}]*\}[^{}]*)*\}[^{}]*)*\}`)
)

func tidy(s string) string {
	return strings.TrimSpace(reBlank.ReplaceAllString(strings.ReplaceAll(s, "\r", ""), "\n\n"))
}

// xmlText turns document XML into plain text: the named closing tags end a line, tabs stay tabs.
func xmlText(b []byte, lineEnds ...string) string {
	s := string(b)
	for _, t := range lineEnds {
		s = strings.ReplaceAll(s, "</"+t+">", "\n")
	}
	s = strings.NewReplacer("<w:tab/>", "\t", "<w:br/>", "\n", "<text:tab/>", "\t", "<text:line-break/>", "\n", "<a:br/>", "\n").Replace(s)
	return html.UnescapeString(reXMLTag.ReplaceAllString(s, ""))
}

func zipRead(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxEntry+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxEntry {
		return nil, errors.New("a part of this file is too large to read")
	}
	return b, nil
}

var reNum = regexp.MustCompile(`\d+`)

func numOf(s string) int { n, _ := strconv.Atoi(reNum.FindString(path.Base(s))); return n }

func extractText(name string, data []byte) (string, error) {
	ext := strings.ToLower(path.Ext(name))
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return "", errors.New("the file looks damaged and couldn't be opened")
		}
		files := map[string]*zip.File{}
		for _, f := range zr.File {
			files[f.Name] = f
		}
		pick := func(prefix, suffix string) []*zip.File {
			var l []*zip.File
			for n, f := range files {
				if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) && !strings.Contains(n[len(prefix):], "/") {
					l = append(l, f)
				}
			}
			sort.Slice(l, func(i, j int) bool { return numOf(l[i].Name) < numOf(l[j].Name) })
			return l
		}
		var sb strings.Builder
		switch {
		case files["word/document.xml"] != nil:
			b, err := zipRead(files["word/document.xml"])
			if err != nil {
				return "", err
			}
			b = bytes.ReplaceAll(b, []byte("</w:p></w:tc>"), []byte("\t")) // table cells share a line
			return tidy(strings.ReplaceAll(xmlText(b, "w:p", "w:tr"), "\t\n", "\n")), nil
		case files["xl/workbook.xml"] != nil:
			return xlsxText(files, pick)
		case files["ppt/presentation.xml"] != nil:
			for i, f := range pick("ppt/slides/", ".xml") {
				b, err := zipRead(f)
				if err != nil {
					return "", err
				}
				fmt.Fprintf(&sb, "## Slide %d\n%s\n\n", i+1, tidy(xmlText(b, "a:p")))
				if nf := files[fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", numOf(f.Name))]; nf != nil {
					if nb, err := zipRead(nf); err == nil {
						if t := tidy(xmlText(nb, "a:p")); len(t) > 3 {
							sb.WriteString("Notes: " + t + "\n\n")
						}
					}
				}
			}
			return tidy(sb.String()), nil
		case files["content.xml"] != nil: // OpenDocument text, spreadsheet, slides
			b, err := zipRead(files["content.xml"])
			if err != nil {
				return "", err
			}
			s := strings.ReplaceAll(string(b), "</table:table-cell>", "\t")
			return tidy(xmlText([]byte(s), "text:p", "text:h", "table:table-row")), nil
		case ext == ".epub" || files["META-INF/container.xml"] != nil:
			var l []*zip.File
			for n, f := range files {
				if strings.HasSuffix(n, ".xhtml") || strings.HasSuffix(n, ".html") || strings.HasSuffix(n, ".htm") {
					l = append(l, f)
				}
			}
			sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
			for _, f := range l {
				if b, err := zipRead(f); err == nil {
					_, t := htmlToText(b)
					sb.WriteString(t + "\n\n")
				}
				if sb.Len() > maxExtract {
					break
				}
			}
			return tidy(sb.String()), nil
		}
		// Any other zip: list what is inside and include the small text files.
		var names []string
		for n := range files {
			names = append(names, n)
		}
		sort.Strings(names)
		sb.WriteString("Archive contents:\n")
		for _, n := range names {
			if !strings.HasSuffix(n, "/") {
				fmt.Fprintf(&sb, "- %s (%d bytes)\n", n, files[n].UncompressedSize64)
			}
		}
		for _, n := range names {
			f := files[n]
			if strings.HasSuffix(n, "/") || f.UncompressedSize64 > 200<<10 || sb.Len() > 600<<10 {
				continue
			}
			if b, err := zipRead(f); err == nil {
				if t, ok := plainText(b); ok && strings.TrimSpace(t) != "" {
					fmt.Fprintf(&sb, "\n<file name=%q>\n%s\n</file>\n", n, t)
				}
			}
		}
		return sb.String(), nil
	}
	if bytes.HasPrefix(data, []byte(`{\rtf`)) {
		s := string(data)
		for i := 0; i < 4; i++ {
			s = reRtfGrp.ReplaceAllString(s, "")
		}
		s = strings.NewReplacer(`\par`, "\n", `\line`, "\n", `\tab`, "\t").Replace(s)
		s = reRtfUni.ReplaceAllStringFunc(s, func(m string) string {
			n, _ := strconv.Atoi(reRtfUni.FindStringSubmatch(m)[1])
			if n < 0 {
				n += 65536
			}
			return string(rune(n))
		})
		s = reRtfHex.ReplaceAllStringFunc(s, func(m string) string {
			n, _ := strconv.ParseUint(m[2:], 16, 8)
			return string(rune(n))
		})
		return tidy(reRtfCtl.ReplaceAllString(s, "")), nil
	}
	if bytes.HasPrefix(data, []byte("%PDF")) {
		return "", errors.New("PDFs are read in the app window; attach it there")
	}
	if bytes.HasPrefix(data, []byte("\xD0\xCF\x11\xE0")) {
		return "", errors.New("old Office files (.doc, .xls, .ppt) can't be read. Save it as .docx, .xlsx or .pptx, or as PDF, and attach that")
	}
	if t, ok := plainText(data); ok {
		return t, nil
	}
	return "", errors.New("this type of file can't be read as text")
}

// plainText accepts UTF-8 and UTF-16 text and rejects binary data.
func plainText(b []byte) (string, bool) {
	if len(b) >= 2 && (b[0] == 0xFF && b[1] == 0xFE || b[0] == 0xFE && b[1] == 0xFF) {
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			if b[0] == 0xFF {
				u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
			} else {
				u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
			}
		}
		return string(utf16.Decode(u)), true
	}
	b = bytes.TrimPrefix(b, []byte("\xEF\xBB\xBF"))
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

func xlsxText(files map[string]*zip.File, pick func(string, string) []*zip.File) (string, error) {
	var shared []string
	if f := files["xl/sharedStrings.xml"]; f != nil {
		b, err := zipRead(f)
		if err != nil {
			return "", err
		}
		for _, si := range strings.Split(string(b), "</si>") {
			if i := strings.Index(si, "<si"); i >= 0 {
				si = regexp.MustCompile(`(?s)<rPh.*?</rPh>`).ReplaceAllString(si[i:], "")
				shared = append(shared, html.UnescapeString(reXMLTag.ReplaceAllString(si, "")))
			}
		}
	}
	var names []string
	if b, err := zipRead(files["xl/workbook.xml"]); err == nil {
		for _, m := range regexp.MustCompile(`<sheet [^>]*name="([^"]*)"`).FindAllStringSubmatch(string(b), -1) {
			names = append(names, html.UnescapeString(m[1]))
		}
	}
	var sb strings.Builder
	for i, f := range pick("xl/worksheets/", ".xml") {
		b, err := zipRead(f)
		if err != nil {
			return "", err
		}
		title := fmt.Sprintf("Sheet %d", i+1)
		if i < len(names) {
			title = names[i]
		}
		sb.WriteString("## " + title + "\n")
		dec := xml.NewDecoder(bytes.NewReader(b))
		var row []string
		var typ, val string
		col, inV, inT := 0, false, false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "row":
					row = row[:0]
				case "c":
					typ, val = "", ""
					for _, a := range t.Attr {
						if a.Name.Local == "t" {
							typ = a.Value
						}
						if a.Name.Local == "r" { // cell reference such as "C7": keep columns aligned
							n := 0
							for _, ch := range a.Value {
								if ch >= 'A' && ch <= 'Z' {
									n = n*26 + int(ch-'A') + 1
								}
							}
							if n > 0 && n <= 500 {
								col = n - 1
							}
						}
					}
				case "v":
					inV = true
				case "t":
					inT = true
				}
			case xml.CharData:
				if inV || inT {
					val += string(t)
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "v":
					inV = false
				case "t":
					inT = false
				case "c":
					if typ == "s" {
						if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 && n < len(shared) {
							val = shared[n]
						}
					}
					for len(row) < col {
						row = append(row, "")
					}
					row = append(row, strings.ReplaceAll(strings.ReplaceAll(val, "\n", " "), "\t", " "))
					col++
				case "row":
					col = 0
					if line := strings.TrimRight(strings.Join(row, "\t"), "\t"); line != "" {
						sb.WriteString(line + "\n")
					}
				}
			}
			if sb.Len() > maxExtract {
				break
			}
		}
		sb.WriteString("\n")
	}
	return tidy(sb.String()), nil
}
