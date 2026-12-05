package requestplugin

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Some upstreams reject a PDF sent as a file part (LAYSO's DeepSeek and GLM
// lines answer 400 to any chat "file" part). On the channels listed in
// RELAY_PDF_AS_TEXT_CHANNELS (comma-separated channel ids) the relay sends the
// PDF's text instead; a PDF without readable text ends the request with an
// attachment error the client should not retry.

// ErrorCodePDFTextUnavailable names a PDF the relay could not turn into text
// for a channel that does not read PDF files.
const ErrorCodePDFTextUnavailable types.ErrorCode = "pdf_text_unavailable"

const pdfDataPrefix = "data:application/pdf;base64,"

var (
	pdfAsTextOnce     sync.Once
	pdfAsTextChannels map[int]bool
)

func pdfAsTextChannelSet() map[int]bool {
	pdfAsTextOnce.Do(func() {
		pdfAsTextChannels = map[int]bool{}
		for _, part := range strings.Split(common.GetEnvOrDefaultString("RELAY_PDF_AS_TEXT_CHANNELS", ""), ",") {
			if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && id > 0 {
				pdfAsTextChannels[id] = true
			}
		}
	})
	return pdfAsTextChannels
}

// inlinePDFText replaces the PDF file parts of an upstream body with their
// text when the attempt's channel does not read PDF files.
func inlinePDFText(info *relaycommon.RelayInfo, body []byte) ([]byte, *types.NewAPIError) {
	if info == nil || info.ChannelMeta == nil || !pdfAsTextChannelSet()[info.ChannelId] {
		return body, nil
	}
	return inlinePDFParts(body)
}

func inlinePDFParts(body []byte) ([]byte, *types.NewAPIError) {
	if !bytes.Contains(body, []byte(pdfDataPrefix)) {
		return body, nil
	}
	out := body
	for _, list := range []string{"messages", "input"} {
		for i, message := range gjson.GetBytes(body, list).Array() {
			for j, part := range message.Get("content").Array() {
				text, name, ok, err := pdfPartText(part)
				if err != nil {
					return nil, types.NewErrorWithStatusCode(err, ErrorCodePDFTextUnavailable, 400, types.ErrOptionWithSkipRetry())
				}
				if !ok {
					continue
				}
				label := "附件"
				if name != "" {
					label = "附件 " + name
				}
				replacement := map[string]any{"type": "text"}
				if part.Get("type").Str == "input_file" {
					replacement["type"] = "input_text"
				}
				replacement["text"] = fmt.Sprintf("【%s 的文字内容（这个型号读不了 PDF 原件，由中转站提取成文字）】\n%s", label, text)
				raw, marshalErr := common.Marshal(replacement)
				if marshalErr != nil {
					return body, nil
				}
				if out, marshalErr = sjson.SetRawBytes(out, fmt.Sprintf("%s.%d.content.%d", list, i, j), raw); marshalErr != nil {
					return body, nil
				}
			}
		}
	}
	return out, nil
}

// pdfPartText reads the text of a chat {"type":"file","file":{...}} or a
// Responses {"type":"input_file",...} part that carries a base64 PDF. ok is
// false for any other value.
func pdfPartText(part gjson.Result) (text, name string, ok bool, err error) {
	var data string
	switch part.Get("type").Str {
	case "file":
		data, name = part.Get("file.file_data").Str, part.Get("file.filename").Str
	case "input_file":
		data, name = part.Get("file_data").Str, part.Get("filename").Str
	default:
		return "", "", false, nil
	}
	encoded, isPDF := strings.CutPrefix(data, pdfDataPrefix)
	if !isPDF {
		return "", "", false, nil
	}
	raw, decodeErr := base64.StdEncoding.DecodeString(encoded)
	if decodeErr != nil || len(raw) > maxDocumentBytes {
		return "", name, true, errors.New("pdf attachment could not be read")
	}
	result := pdfText(raw, maxRequestTextChars, time.Now().Add(documentTimeout))
	text = strings.TrimSpace(result.text)
	if text == "" {
		return "", name, true, errors.New("pdf attachment has no readable text")
	}
	if result.truncated {
		text += "\n（后面的内容太长，没有放进来）"
	}
	return text, name, true, nil
}
