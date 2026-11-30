package model

import "github.com/gin-gonic/gin"

const BanlvRunIDHeader = "X-Banlv-Run-Id"

func ValidBanlvRunID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, ch := range id {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return true
}

func BanlvRunID(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	id := c.GetHeader(BanlvRunIDHeader)
	if !ValidBanlvRunID(id) {
		return ""
	}
	return id
}

func AppendBanlvRunID(c *gin.Context, other *LogOther) {
	if id := BanlvRunID(c); id != "" && other != nil {
		other.SetPublic("run_id", id)
	}
}
