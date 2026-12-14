package report

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"

	"gondar/db"
)

var reportCredentialHeader = regexp.MustCompile(`(?im)^([\t ]*(?:Authorization|Proxy-Authorization|Cookie|Set-Cookie)[\t ]*:)[^\r\n]*(?:\r?\n[\t ]+[^\r\n]*)*`)
var reportCredentialJSON = regexp.MustCompile(`(?i)("(?:password|passwd|api_key|client_secret|access_token|refresh_token)"\s*:\s*)"(?:\\.|[^"\\])*"`)

func completeReportPacket(head string, body []byte) (text, note string) {
	// Keep originals and hashes unchanged. Only the report presentation masks
	// explicit authentication fields; it never discards the rest of a long body.
	cleanHead := reportCredentialHeader.ReplaceAllString(head, "$1 [已隐藏鉴权字段]")
	if cleanHead != head {
		note = "鉴权字段已遮盖；原件及正文摘要保留。"
	}
	value := string(body)
	if xmlPacketText(body) {
		clean := reportCredentialJSON.ReplaceAllString(value, `${1}"[已隐藏鉴权字段]"`)
		if clean != value {
			note = "鉴权字段已遮盖；原件及正文摘要保留。"
		}
		value = clean
	}
	packet := []byte(strings.TrimRight(cleanHead, "\r\n") + "\r\n\r\n" + value)
	if !xmlPacketText(packet) {
		encoded := base64.StdEncoding.EncodeToString(packet)
		var lines []string
		for len(encoded) > 76 {
			lines = append(lines, encoded[:76])
			encoded = encoded[76:]
		}
		lines = append(lines, encoded)
		return strings.Join(lines, "\n"), note + " 报文含二进制或不可打印字节，以下以Base64完整呈现。"
	}
	return string(packet), note
}

func xmlPacketText(body []byte) bool {
	if !utf8.Valid(body) {
		return false
	}
	for _, r := range string(body) {
		if r != '\t' && r != '\n' && r != '\r' && (r < 0x20 || r == 0xfffe || r == 0xffff) {
			return false
		}
	}
	return true
}

func writeCompleteTrafficDocx(d *Docx, f *db.DBFinding, b db.FindingTrafficBinding, locale Locale) bool {
	bodies, ok := f.ReportBodies[b.ID]
	if !ok {
		return false
	}
	for _, side := range []struct {
		cn, tw, en, head string
		body             []byte
	}{
		{"完整请求", "完整請求", "Complete request", b.Snapshot.ReqHead, bodies.Request},
		{"完整响应", "完整回應", "Complete response", b.Snapshot.RespHead, bodies.Response},
	} {
		d.deliveryLabel(locale.text(side.cn, side.tw, side.en))
		text, note := completeReportPacket(side.head, side.body)
		if note != "" {
			note = strings.ReplaceAll(note, "鉴权字段已遮盖；原件及正文摘要保留。", locale.text("鉴权字段已遮盖；原件及正文摘要保留。", "鑑權欄位已遮蓋；原件與正文摘要保留。", "Authentication fields are masked; originals and body hashes are retained."))
			note = strings.ReplaceAll(note, "报文含二进制或不可打印字节，以下以Base64完整呈现。", locale.text("报文含二进制或不可打印字节，以下以Base64完整呈现。", "報文含二進位或不可列印位元組，以下以Base64完整呈現。", "The packet contains binary or non-printable bytes; complete Base64 content follows."))
			d.P(note)
		}
		d.Code(text)
	}
	return true
}

func writeCompleteTrafficMarkdown(out *strings.Builder, f *db.DBFinding, b db.FindingTrafficBinding) {
	bodies, ok := f.ReportBodies[b.ID]
	if !ok {
		return
	}
	for _, side := range []struct {
		title, head string
		body        []byte
	}{
		{"完整请求", b.Snapshot.ReqHead, bodies.Request}, {"完整响应", b.Snapshot.RespHead, bodies.Response},
	} {
		out.WriteString("\n**" + side.title + "**\n\n")
		text, note := completeReportPacket(side.head, side.body)
		if note != "" {
			out.WriteString(note + "\n\n")
		}
		out.WriteString(evidenceMarkdownBlock(text))
	}
}
