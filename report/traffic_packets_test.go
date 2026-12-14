package report

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"gondar/db"
)

func TestCompletePacketKeepsTailAndMasksAuthentication(t *testing.T) {
	body := []byte(`{"password":"synthetic-private-value","data":"` + strings.Repeat("保存正文", 20000) + `末尾"}`)
	text, note := completeReportPacket("POST /saved HTTP/1.1\r\nHost: fixture.test\r\nAuthorization: Bearer synthetic-auth\r\n", body)
	if !strings.Contains(text, "末尾") || strings.Contains(text, "synthetic-auth") || strings.Contains(text, "synthetic-private-value") || note == "" {
		t.Fatal("complete presentation truncated the body or exposed authentication")
	}
	if !bytes.Contains(body, []byte("synthetic-private-value")) {
		t.Fatal("report mutated the stored original")
	}
}

func TestBinaryPacketsAreReversibleAndValidWordXML(t *testing.T) {
	body := []byte{0, 1, 255, '<', '&', '\n'}
	head := "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\n"
	text, note := completeReportPacket(head, body)
	raw, err := base64.StdEncoding.DecodeString(text)
	want := append([]byte(strings.TrimRight(head, "\r\n")+"\r\n\r\n"), body...)
	if err != nil || !bytes.Equal(raw, want) || !strings.Contains(note, "Base64") {
		t.Fatalf("binary original was lossy: %v", err)
	}
	f := &db.DBFinding{ID: 1, TrafficBindings: []db.FindingTrafficBinding{{ID: 2, Snapshot: db.TrafficEvidenceSnapshot{RespHead: head}}}, ReportBodies: map[int64]db.FindingReportBodies{2: {Response: body}}}
	for _, locale := range []Locale{LocaleZhCN, LocaleZhTW, LocaleEnUS} {
		x := findingDeliveryDocXML(t, BuildFindingDocx(FindingDocxInput{Finding: f, Locale: locale}))
		decoder := xml.NewDecoder(strings.NewReader(x))
		var paragraph strings.Builder
		inText, found := false, false
		for {
			token, readErr := decoder.Token()
			err = readErr
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s invalid XML: %v", locale, err)
			}
			switch value := token.(type) {
			case xml.StartElement:
				switch value.Name.Local {
				case "p":
					paragraph.Reset()
				case "t":
					inText = true
				case "br":
					paragraph.WriteByte('\n')
				}
			case xml.EndElement:
				if value.Name.Local == "t" {
					inText = false
				}
				if value.Name.Local == "p" {
					decoded, e := base64.StdEncoding.DecodeString(paragraph.String())
					found = found || (e == nil && bytes.Equal(decoded, want))
				}
			case xml.CharData:
				if inText {
					paragraph.Write(value)
				}
			}
		}
		if !found {
			t.Fatal("Word omitted encoded packet bytes")
		}
	}
}
