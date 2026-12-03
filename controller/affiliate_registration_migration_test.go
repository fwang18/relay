package controller

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

type priorAffRegistration struct {
	Id        int
	UserId    int    `gorm:"uniqueIndex"`
	InviterId int    `gorm:"index"`
	Source    string `gorm:"size:12"`
	IP        string `gorm:"index;size:64"`
	DeviceID  string `gorm:"index;size:128"`
	Abnormal  bool   `gorm:"index"`
	CreatedAt int64  `gorm:"index"`
}

func (priorAffRegistration) TableName() string { return "aff_registrations" }

func TestAffiliateRegistrationSchema(t *testing.T) {
	dialect := os.Getenv("TEST_SECURITY_DIALECT")
	if dialect == "" {
		dialect = "sqlite"
	}
	dsn := os.Getenv("TEST_" + strings.ToUpper(dialect) + "_DSN")
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprintf("upgrade=%t", upgrade), func(t *testing.T) {
			db, _ := newAuditTestDatabase(t, dialect, dsn)
			versionQuery := "SELECT version()"
			if dialect == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database: %s %s", dialect, version)

			if upgrade {
				require.NoError(t, db.AutoMigrate(&priorAffRegistration{}))
				legacy := priorAffRegistration{UserId: 10, InviterId: 20, Source: "download", CreatedAt: 900}
				require.NoError(t, db.Create(&legacy).Error)
			}
			for range 2 {
				require.NoError(t, db.AutoMigrate(&model.AffRegistration{}))
			}
			if upgrade {
				var legacy model.AffRegistration
				require.NoError(t, db.Where("user_id = ?", 10).First(&legacy).Error)
				require.Equal(t, "download", legacy.Source)
				require.Equal(t, 20, legacy.InviterId)
				require.EqualValues(t, 900, legacy.CreatedAt)
			}
			for _, field := range []string{"UserId", "InviterId", "IP", "DeviceID", "Abnormal", "CreatedAt"} {
				require.True(t, db.Migrator().HasIndex(&model.AffRegistration{}, field), field)
			}

			tagged := model.AffRegistration{UserId: 11, InviterId: 20, Source: "installer_tag"}
			require.NoError(t, db.Create(&tagged).Error)
			var reloaded model.AffRegistration
			require.NoError(t, db.First(&reloaded, tagged.Id).Error)
			require.Equal(t, tagged.Source, reloaded.Source)
			require.Error(t, db.Create(&model.AffRegistration{UserId: tagged.UserId}).Error)
		})
	}
}
