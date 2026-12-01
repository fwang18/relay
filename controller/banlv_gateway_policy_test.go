package controller

import "testing"

func TestBanlvGatewayPolicy(t *testing.T) {
	tests := []struct {
		name, mode, allowedIDs, allowedGroups, excludedIDs, group string
		userID                                                    int
		want                                                      bool
	}{
		{"all opens for ordinary user", "all", "", "", "", "default", 7, true},
		{"allowlist opens for listed user", "allowlist", "7", "", "", "default", 7, true},
		{"allowlist closes for unlisted user", "allowlist", "7", "", "", "default", 8, false},
		{"allowlist accepts group", "allowlist", "", "vip", "", "vip", 8, true},
		{"excluded user is always closed", "all", "", "", "7", "vip", 7, false},
		{"off closes for listed user", "off", "7", "vip", "", "vip", 7, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := banlvGatewayPolicy(tt.mode, tt.allowedIDs, tt.allowedGroups, tt.excludedIDs, tt.userID, tt.group)
			if got.Visible != tt.want || got.Enabled != tt.want {
				t.Fatalf("policy=%+v want=%v", got, tt.want)
			}
		})
	}
}
