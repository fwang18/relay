package controller

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type installerRoundTripper func(*http.Request) (*http.Response, error)

func (transport installerRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func windowsInstallerFixture(signed bool) []byte {
	binaryData := make([]byte, 8192)
	copy(binaryData, "MZ")
	binary.LittleEndian.PutUint32(binaryData[0x3c:], 0x80)
	copy(binaryData[0x80:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(binaryData[0x80+20:], 224)
	optional := binaryData[0x80+24:]
	binary.LittleEndian.PutUint16(optional, 0x10b)
	binary.LittleEndian.PutUint32(optional[92:], 16)
	if signed {
		binary.LittleEndian.PutUint32(optional[128:], 4096)
		binary.LittleEndian.PutUint32(optional[132:], 512)
	}
	return binaryData
}

func macImageFixture(placeholderAt ...int) []byte {
	image := bytes.Repeat([]byte{0xA5}, 4096)
	for _, offset := range placeholderAt {
		copy(image[offset:], banlvMacPlaceholder)
	}
	return image
}

func TestAffiliateInstallerDownload(t *testing.T) {
	inviter, _ := setupSecurityEnrollmentTest(t)
	require.NoError(t, model.DB.Model(inviter).Update("aff_code", "Ab12").Error)
	require.NoError(t, model.DB.AutoMigrate(&model.AffDownload{}))

	const fileName = "attachment; filename=Banlv-Windows.exe"
	const tag = "BANLVAFF01Ab12____________________________c2f81261"
	t.Setenv("BANLV_COS_SECRET_ID", "test-id")
	t.Setenv("BANLV_COS_SECRET_KEY", "test-key")
	withTag := func(image []byte, offset int) []byte {
		tagged := bytes.Clone(image)
		copy(tagged[offset:], tag)
		return tagged
	}
	macImage := macImageFixture(1000)
	twoCopies := macImageFixture(1000, 3000)
	for _, test := range []struct {
		name     string
		platform string
		code     string
		signed   bool
		body     []byte
		meta     string
		status   int
		fetch    bool
		want     []byte
	}{
		{name: "tagged Windows download", platform: "win", code: "Ab12", status: 200, fetch: true},
		{name: "signed Windows keeps direct download", platform: "win", code: "Ab12", signed: true, status: 302, fetch: true},
		{name: "no code keeps direct download", platform: "win", status: 302},
		{name: "unknown code keeps direct download", platform: "win", code: "None", status: 302},
		{name: "Mac without placeholder metadata keeps URL attribution", platform: "mac", code: "Ab12", body: macImage, status: 302, fetch: true},
		{name: "Mac metadata for another file size keeps URL attribution", platform: "mac", code: "Ab12", body: macImage, meta: "v1;4095;1000:0:50", status: 302, fetch: true},
		{name: "Mac malformed metadata keeps URL attribution", platform: "mac", code: "Ab12", body: macImage, meta: "v1;4096;1000:10:50", status: 302, fetch: true},
		{name: "Mac no code keeps direct download", platform: "mac", status: 302},
		{name: "tagged Mac image", platform: "mac", code: "Ab12", body: macImage, meta: "v1;4096;1000:0:50", status: 200, fetch: true, want: withTag(macImage, 1000)},
		{name: "Mac placeholder split across chunks", platform: "mac", code: "Ab12", body: macImage, meta: "v1;4096;1000:0:20,1020:20:30", status: 200, fetch: true, want: withTag(macImage, 1000)},
		{name: "Mac placeholder written twice", platform: "mac", code: "Ab12", body: twoCopies, meta: "v1;4096;1000:0:50,3000:0:50", status: 200, fetch: true, want: withTag(withTag(twoCopies, 1000), 3000)},
		{name: "Mac bytes that are not the placeholder pass through", platform: "mac", code: "Ab12", body: macImage, meta: "v1;4096;2000:0:50", status: 200, fetch: true, want: macImage},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := test.body
			source := common.BanlvDownloadMacURL
			if test.platform == "win" {
				base = windowsInstallerFixture(test.signed)
				source = common.BanlvDownloadWinURL
			}
			calls := 0
			client := &http.Client{Transport: installerRoundTripper(func(request *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, source, request.URL.String())
				require.Empty(t, request.Header.Get("Range"))
				header := http.Header{"Content-Disposition": {fileName}}
				if test.meta != "" {
					header.Set("X-Cos-Meta-Banlv-Aff", test.meta)
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        header,
					ContentLength: int64(len(base)),
					Body:          io.NopCloser(bytes.NewReader(base)),
				}, nil
			})}
			router := gin.New()
			router.GET("/dl/:platform", func(c *gin.Context) { redirectBanlvDownload(c, client) })
			request := httptest.NewRequest(http.MethodGet, "/dl/"+test.platform+"?aff="+test.code, nil)
			request.Header.Set("Range", "bytes=0-255")
			result := httptest.NewRecorder()
			router.ServeHTTP(result, request)
			require.Equal(t, test.status, result.Code)
			require.Equal(t, "no-store", result.Header().Get("Cache-Control"))
			if test.fetch {
				require.Equal(t, 1, calls)
			} else {
				require.Zero(t, calls)
			}
			if test.status == 200 {
				want := test.want
				if test.platform == "win" {
					want = append(base, tag...)
				}
				require.Equal(t, fileName, result.Header().Get("Content-Disposition"))
				require.Equal(t, "none", result.Header().Get("Accept-Ranges"))
				require.Equal(t, strconv.Itoa(len(want)), result.Header().Get("Content-Length"))
				require.Equal(t, want, result.Body.Bytes())
				return
			}
			target, err := result.Result().Location()
			require.NoError(t, err)
			require.Empty(t, target.Query().Get("response-content-disposition"))
			expectedCode := ""
			if test.code == "Ab12" {
				expectedCode = test.code
			}
			require.Equal(t, expectedCode, target.Query().Get("aff"))
		})
	}
}

func TestRegisterUsesInstallerTagAndPreservesExistingBinding(t *testing.T) {
	inviter, _ := setupSecurityEnrollmentTest(t)
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.AffDownload{}, &model.AffRegistration{}, &model.AffRegistrationGate{}))
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	require.NoError(t, db.Model(inviter).Update("aff_code", "Ab12").Error)
	other := model.User{Username: "second-inviter", AffCode: "Cd34", Role: common.RoleCommonUser}
	require.NoError(t, db.Create(&other).Error)

	register, password, email := common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled
	common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled = true, true, false
	t.Cleanup(func() {
		common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled = register, password, email
	})

	const ip = "203.0.113.25"
	now := common.GetTimestamp()
	require.NoError(t, db.Create(&[]model.AffDownload{
		{Code: "Ab12", IP: ip, CreatedAt: now - 10},
		{Code: "Cd34", IP: ip, CreatedAt: now - 5},
	}).Error)
	router := gin.New()
	router.POST("/register", Register)
	registered := func(username, code, source string) bool {
		body, err := common.Marshal(map[string]string{
			"username": username, "password": "ExamplePass123", "aff_code": code, "aff_source": source,
		})
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/register", bytes.NewReader(body))
		request.RemoteAddr = ip + ":12345"
		result := httptest.NewRecorder()
		router.ServeHTTP(result, request)
		var response struct {
			Success bool   `json:"success"`
			Message string `json:"message"`
		}
		require.NoError(t, common.Unmarshal(result.Body.Bytes(), &response))
		if !response.Success {
			t.Log(response.Message)
		}
		return response.Success
	}
	require.True(t, registered("tagged-user", "Ab12", "installer_tag"))
	require.True(t, registered("no-tag-user", "", ""))
	require.False(t, registered("tagged-user", "Cd34", "installer_tag"))

	var tagged, untagged model.User
	require.NoError(t, db.Where("username = ?", "tagged-user").First(&tagged).Error)
	require.NoError(t, db.Where("username = ?", "no-tag-user").First(&untagged).Error)
	require.Equal(t, inviter.Id, tagged.InviterId)
	require.Zero(t, untagged.InviterId)
	var registration model.AffRegistration
	require.NoError(t, db.Where("user_id = ?", tagged.Id).First(&registration).Error)
	require.Equal(t, inviter.Id, registration.InviterId)
	require.Equal(t, "installer_tag", registration.Source)
}
