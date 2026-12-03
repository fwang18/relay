package service

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

func TestBanlvFeedbackCardKeepsUserTextPlain(t *testing.T) {
	card := BanlvFeedbackCard(model.BanlvFeedback{
		ID: 12, UserID: 7, Text: `<at user_id="all">所有人</at> 打不开`, Source: "error",
		Version: "0.1.19", System: "Darwin", CreatedAt: 1764662400,
	}, "alice")
	body, err := common.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{"【办侣】用户反馈 #12", "alice（ID 7）", "报错行", "0.1.19 · Darwin", "看反馈 #12"} {
		if !strings.Contains(text, want) {
			t.Fatalf("card misses %q: %s", want, text)
		}
	}
	if strings.Contains(text, "lark_md") {
		t.Fatal("user text must not be rendered as markdown")
	}
}
