package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserUsageLogHidesUpstreamErrorsAndDisplaysRedemptionInYuan(t *testing.T) {
	const private = "ExampleRelay failed (request id: upstream-trace)"
	errorLog := &Log{
		Type: LogTypeError, ChannelId: 12, Content: private,
		RequestId: "local-trace", UpstreamRequestId: "upstream-trace",
		Other: `{"status_code":502,"error_type":"openai_error","error_code":"unknown_error","content_parts":[{"key":"ExampleRelay"}]}`,
	}
	redemption := &Log{
		Type: LogTypeTopup, Content: "Topped up ＄20.000000 with a redemption code, code ID 31",
		Other: `{"content_parts":[{"key":"Topped up {{quota}} with a redemption code, code ID {{id}}","params":{"quota":"＄20.000000","id":31}}]}`,
	}
	legacy := &Log{Type: LogTypeTopup, Content: "Topped up ＄20.000000 with a redemption code, code ID 12"}
	online := &Log{Type: LogTypeTopup, Content: "Online top-up succeeded, amount added: ＄20.000000"}
	partial := &Log{Type: LogTypeConsume, Other: `{"stream_status":{"end_error":"ExampleRelay disconnected","errors":["example.invalid"],"error_count":1}}`}
	formatUserLogs([]*Log{errorLog, redemption, legacy, online, partial}, 0)
	require.Equal(t, "模型服务暂时繁忙，请稍后重试。", errorLog.Content)
	require.Empty(t, errorLog.UpstreamRequestId)
	require.Equal(t, "local-trace", errorLog.RequestId)
	require.NotContains(t, errorLog.Other, "ExampleRelay")
	require.Contains(t, redemption.Content, "¥20.000000")
	require.Contains(t, redemption.Other, "¥20.000000")
	require.Contains(t, legacy.Content, "¥20.000000")
	require.Contains(t, online.Content, "＄20.000000")
	require.NotContains(t, partial.Other, "ExampleRelay")
	require.NotContains(t, partial.Other, "example.invalid")
	require.Contains(t, partial.Other, `"error_count":1`)
}
