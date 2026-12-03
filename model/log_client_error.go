package model

import (
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func formatUserLogContent(log *Log) {
	if endError := gjson.Get(log.Other, "stream_status.end_error"); endError.Exists() {
		message := common.RelayClientErrorMessage(0, "", endError.Str, true)
		if other, err := sjson.Set(log.Other, "stream_status.end_error", message); err == nil {
			log.Other = other
		}
	}
	if gjson.Get(log.Other, "stream_status.errors").Exists() {
		if other, err := sjson.Delete(log.Other, "stream_status.errors"); err == nil {
			log.Other = other
		}
	}
	switch log.Type {
	case LogTypeError:
		if log.Content == "" {
			return
		}
		status := int(gjson.Get(log.Other, "status_code").Int())
		if status == 0 {
			_, _ = fmt.Sscanf(log.Content, "status_code=%d", &status)
		}
		code := types.ErrorCode(gjson.Get(log.Other, "error_code").Str)
		upstream := log.ChannelId > 0
		message := common.RelayClientErrorMessage(status, code, log.Content, upstream)
		if message != log.Content {
			log.Content = message
			if other, err := sjson.Delete(log.Other, logOtherContentPartsKey); err == nil {
				log.Other = other
			}
		}
	case LogTypeTopup:
		// Guizhi's redemption codes are yuan-denominated at one quota unit
		// per yuan. Apply the correction when displaying legacy entries too.
		if strings.HasPrefix(log.Content, "Topped up ＄") && strings.Contains(log.Content, " with a redemption code, code ID ") {
			log.Content = strings.Replace(log.Content, "＄", "¥", 1)
			part := logOtherContentPartsKey + ".0"
			key := gjson.Get(log.Other, part+".key").Str
			quota := gjson.Get(log.Other, part+".params.quota").Str
			if key == "Topped up {{quota}} with a redemption code, code ID {{id}}" && strings.HasPrefix(quota, "＄") {
				if other, err := sjson.Set(log.Other, part+".params.quota", "¥"+strings.TrimPrefix(quota, "＄")); err == nil {
					log.Other = other
				}
			}
		}
	}
}
