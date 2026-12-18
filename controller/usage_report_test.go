package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Fixture accounts. The caller's identity comes from test headers, standing in for the
// authentication middleware that sets "id" and "role" in production.
const (
	usageRootUser   = 14
	usageOrgAAdmin  = 10
	usageOrgAMember = 11
	usageOrgBMember = 12
	usageNoOrgUser  = 13
	usageOrgA       = 1
	usageOrgB       = 2
)

func setupUsageReportEndpoints(t *testing.T) *gin.Engine {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/usage-report.db?_pragma=busy_timeout(30000)&_txlock=immediate"), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { closeGormHandles(db) })
	return seedUsageReportEndpoints(t, db, common.DatabaseTypeSQLite)
}

func seedUsageReportEndpoints(t *testing.T, db *gorm.DB, dialect common.DatabaseType) *gin.Engine {
	t.Helper()
	base := time.Now().Add(-23 * time.Hour).Unix()
	gin.SetMode(gin.TestMode)
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(dialect, dialect)
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousMain, previousLog)
	})
	require.NoError(t, db.AutoMigrate(&model.Organization{}, &model.OrganizationMembership{}, &model.Log{}))

	require.NoError(t, db.Create(&model.Organization{Id: usageOrgA, Name: "Org A", Status: model.OrganizationStatusActive, CreatedTime: 1, UpdatedTime: 1}).Error)
	require.NoError(t, db.Create(&model.Organization{Id: usageOrgB, Name: "Org B", Status: model.OrganizationStatusActive, CreatedTime: 1, UpdatedTime: 1}).Error)
	memberships := []model.OrganizationMembership{
		{OrganizationId: usageOrgA, UserId: usageOrgAAdmin, Role: model.OrganizationRoleAdmin, Status: model.OrganizationMembershipActive, CreatedTime: 1, UpdatedTime: 1},
		{OrganizationId: usageOrgA, UserId: usageOrgAMember, Role: model.OrganizationRoleMember, Status: model.OrganizationMembershipActive, CreatedTime: 1, UpdatedTime: 1},
		{OrganizationId: usageOrgB, UserId: usageOrgBMember, Role: model.OrganizationRoleMember, Status: model.OrganizationMembershipActive, CreatedTime: 1, UpdatedTime: 1},
	}
	require.NoError(t, db.Create(&memberships).Error)
	logs := []model.Log{
		{UserId: usageOrgAAdmin, Username: "org-a-admin", Type: model.LogTypeConsume, ModelName: "m1", Quota: 100, TokenName: "k1", RequestId: "a-admin", CreatedAt: base + 60, BillingOrganizationId: usageOrgA, ChannelId: 3, Ip: "10.1.1.1", UseTime: 2, Group: "default"},
		{UserId: usageOrgAMember, Username: "org-a-member", Type: model.LogTypeConsume, ModelName: "m1", Quota: 40, TokenName: "k2", RequestId: "a-member", CreatedAt: base + 120, BillingOrganizationId: usageOrgA, ChannelId: 3, Ip: "10.1.1.2"},
		{UserId: usageOrgAMember, Username: "org-a-member", Type: model.LogTypeConsume, ModelName: "m2", Quota: 15, TokenName: "k3", RequestId: "a-member-personal", CreatedAt: base + 180, BillingOrganizationId: 0, ChannelId: 4, Ip: "10.1.1.3"},
		{UserId: usageOrgBMember, Username: "org-b-member", Type: model.LogTypeConsume, ModelName: "m1", Quota: 70, TokenName: "k4", RequestId: "b-member", CreatedAt: base + 240, BillingOrganizationId: usageOrgB, ChannelId: 5, Ip: "10.2.2.2"},
		{UserId: usageNoOrgUser, Username: "no-org", Type: model.LogTypeConsume, ModelName: "m1", Quota: 9, TokenName: "k5", RequestId: "personal", CreatedAt: base + 300, BillingOrganizationId: 0, ChannelId: 6, Ip: "10.3.3.3"},
	}
	require.NoError(t, db.Create(&logs).Error)

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("id", headerInt(c, "X-Test-User"))
		c.Set("role", headerInt(c, "X-Test-Role"))
		c.Next()
	})
	engine.GET("/api/data/self/account-status", GetOverviewAccountStatus)
	group := engine.Group("/api/usage")
	group.GET("/summary", GetUsageSummary)
	group.GET("/trend", GetUsageTrend)
	group.GET("/models", GetUsageModels)
	group.GET("/rankings", GetUsageRankings)
	group.GET("/records", GetUsageRecords)
	group.GET("/model-options", GetUsageModelOptions)
	v2 := engine.Group("/api/usage/v2")
	v2.GET("/summary", GetUsageSummary)
	v2.GET("/model-options", GetUsageModelOptions)
	v2.GET("/records", GetUsageRecords)
	v2.GET("/rankings", GetUsageRankings)
	return engine
}

func headerInt(c *gin.Context, name string) int {
	value, _ := strconv.Atoi(c.GetHeader(name))
	return value
}

// usageCall sends a request as the given user and role. Query parameters are added as-is.
func usageCall(t *testing.T, engine *gin.Engine, user int, role int, path string) (int, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Test-User", strconv.Itoa(user))
	request.Header.Set("X-Test-Role", strconv.Itoa(role))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	var body map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &body))
	return recorder.Code, body
}

func usageData(body map[string]any) map[string]any {
	data, _ := body["data"].(map[string]any)
	return data
}

func usageItemKeys(body map[string]any) map[string]bool {
	keys := map[string]bool{}
	items, _ := usageData(body)["items"].([]any)
	if len(items) == 0 {
		return keys
	}
	item, _ := items[0].(map[string]any)
	for key := range item {
		keys[key] = true
	}
	return keys
}

// The company record is the shape organization administrators receive. Platform records add
// the operations fields; self records add the payer. Nothing else is returned.
var (
	usageCompanyKeys = []string{"id", "created_at", "type", "username", "token_name", "model_name", "quota",
		"prompt_tokens", "completion_tokens", "use_time", "is_stream", "request_id"}
	usagePlatformKeys = []string{"user_id", "token_id", "group", "channel_id", "ip", "billing_organization_id"}
	usageSelfKeys     = []string{"billing_organization_id", "billing_organization_name"}
)

func assertKeysExactly(t *testing.T, got map[string]bool, want ...[]string) {
	t.Helper()
	expected := map[string]bool{}
	for _, group := range want {
		for _, key := range group {
			expected[key] = true
		}
	}
	assert.Equal(t, expected, got)
}

func TestOverviewAccountStatusDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var db *gorm.DB
			switch dialect {
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				parsed, err := url.Parse(dsn)
				require.NoError(t, err)
				require.True(t, parsed.Hostname() == "127.0.0.1" && parsed.Port() == "5432" && parsed.Path == "/newapi_e2e", "this test only uses the local PostgreSQL E2E database")
				base, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
				require.NoError(t, err)
				t.Cleanup(func() { closeGormHandles(base) })
				db = base.Begin()
				require.NoError(t, db.Error)
				t.Cleanup(func() { assert.NoError(t, db.Rollback().Error) })
				name := clause.Table{Name: fmt.Sprintf("overview_test_%d", time.Now().UnixNano())}
				require.NoError(t, db.Exec("CREATE SCHEMA ?", name).Error)
				require.NoError(t, db.Exec("SET LOCAL search_path TO ?", name).Error)
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				db, _ = newAuditTestDatabase(t, dialect, dsn)
			default:
				db, _ = newAuditTestDatabase(t, dialect, "")
			}
			versionQuery := "SELECT version()"
			if dialect == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)
			engine := seedUsageReportEndpoints(t, db, common.DatabaseType(dialect))
			require.NoError(t, db.AutoMigrate(&model.OrganizationMemberQuota{}))
			require.NoError(t, db.Create(&[]model.OrganizationMemberQuota{
				{OrganizationId: usageOrgA, UserId: usageOrgAMember, AllocatedQuota: 500, UsedQuota: 40},
				{OrganizationId: usageOrgA, UserId: usageOrgAAdmin, AllocatedQuota: 900, UsedQuota: 100},
				{OrganizationId: usageOrgB, UserId: usageOrgAMember, AllocatedQuota: 100, UsedQuota: 25},
			}).Error)
			now := time.Now()
			require.NoError(t, db.Create(&[]model.Log{
				{UserId: usageOrgAMember, Type: model.LogTypeConsume, Quota: 25, BillingOrganizationId: usageOrgB, CreatedAt: now.Add(-time.Hour).Unix()},
				{UserId: usageOrgAMember, Type: model.LogTypeConsume, Quota: 999, BillingOrganizationId: usageOrgA, CreatedAt: now.Add(-25 * time.Hour).Unix()},
				{UserId: usageOrgAMember, Type: model.LogTypeConsume, Quota: 999, CreatedAt: now.Add(time.Hour).Unix()},
			}).Error)

			const path = "/api/data/self/account-status?view=platform&user_id=12&organization_id=2&start_timestamp=1"
			code, body := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, path)
			require.Equal(t, http.StatusOK, code)
			data := usageData(body)
			assert.Equal(t, float64(15), data["personal_usage"])
			assert.Equal(t, map[string]any{"id": float64(usageOrgA), "name": "Org A", "remaining_quota": float64(460), "recent_usage": float64(40)}, data["organization"])

			code, body = usageCall(t, engine, usageOrgAAdmin, common.RoleRootUser, path)
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, float64(0), usageData(body)["personal_usage"])
			assert.Equal(t, map[string]any{"id": float64(usageOrgA), "name": "Org A", "remaining_quota": float64(800), "recent_usage": float64(100)}, usageData(body)["organization"])

			// The account survives leaving; its old quota row and settled logs still exist.
			require.NoError(t, db.Where("user_id = ?", usageOrgAMember).Delete(&model.OrganizationMembership{}).Error)
			code, body = usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, path)
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, map[string]any{"organization": nil, "personal_usage": float64(15)}, usageData(body))
			code, body = usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/v2/summary?view=self&payer_type=organization")
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, float64(1064), usageData(body)["summary"].(map[string]any)["consume_quota"], "leaving does not erase settled history")

			require.NoError(t, db.Create(&model.OrganizationMembership{OrganizationId: usageOrgB, UserId: usageOrgAMember, Role: model.OrganizationRoleMember, Status: model.OrganizationMembershipActive}).Error)
			code, body = usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, path)
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, map[string]any{"id": float64(usageOrgB), "name": "Org B", "remaining_quota": float64(75), "recent_usage": float64(25)}, usageData(body)["organization"])

			// A member without an allocation or organization-paid requests has real zeros.
			require.NoError(t, db.Create(&model.OrganizationMembership{OrganizationId: usageOrgB, UserId: usageNoOrgUser, Role: model.OrganizationRoleMember, Status: model.OrganizationMembershipActive}).Error)
			code, body = usageCall(t, engine, usageNoOrgUser, common.RoleCommonUser, path)
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, map[string]any{"id": float64(usageOrgB), "name": "Org B", "remaining_quota": float64(0), "recent_usage": float64(0)}, usageData(body)["organization"])
		})
	}
}

func TestUsagePayerJobReauthorization(t *testing.T) {
	setupUsageReportEndpoints(t)
	resolved, err := service.ResolveUsageJobScope(usageOrgAAdmin, common.RoleCommonUser, "v2:organization:organization", usageOrgA, 0)
	require.NoError(t, err)
	assert.Equal(t, usageOrgA, resolved.Scope.OrganizationId)
	_, err = service.ResolveUsageJobScope(usageOrgAMember, common.RoleCommonUser, "v2:organization:organization", usageOrgA, 0)
	assert.Error(t, err)
	_, err = service.ResolveUsageScope(usageOrgAAdmin, common.RoleCommonUser, service.UsageScopeRequest{View: "v2:organization:organization"})
	assert.Error(t, err)
	_, err = service.ResolveUsageScope(usageOrgAMember, common.RoleCommonUser, service.UsageScopeRequest{View: service.UsageViewOrganization, PayerType: "organization"})
	assert.Error(t, err)
}

func TestUsagePayerIsolationV2(t *testing.T) {
	engine := setupUsageReportEndpoints(t)
	require.NoError(t, model.LOG_DB.Create(&model.Log{UserId: usageOrgAMember, Type: model.LogTypeConsume, ModelName: "historical", Quota: 20, CreatedAt: time.Now().Unix() - 1000, BillingOrganizationId: usageOrgB}).Error)
	cases := []struct {
		user, role int
		payer      string
		want       float64
		view       string
	}{
		{usageRootUser, common.RoleRootUser, "personal", 24, "platform"},
		{usageRootUser, common.RoleRootUser, "organization", 230, "platform"},
		{usageOrgAAdmin, common.RoleCommonUser, "personal", 0, "self"},
		{usageOrgAAdmin, common.RoleCommonUser, "organization", 140, "organization"},
		{usageOrgAMember, common.RoleCommonUser, "personal", 15, "self"},
		{usageOrgAMember, common.RoleCommonUser, "organization", 60, "self"},
	}
	for _, tc := range cases {
		status, body := usageCall(t, engine, tc.user, tc.role, "/api/usage/v2/summary?payer_type="+tc.payer)
		require.Equal(t, http.StatusOK, status, "%v", body)
		assert.Equal(t, tc.view, usageMetaScopeView(t, body))
		summary := usageData(body)["summary"].(map[string]any)
		assert.Equal(t, tc.want, summary["consume_quota"])
	}
	status, _ := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/v2/records?payer_type=organization&user_id=12")
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/v2/summary?payer_type=invalid")
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestUsagePersonalUserFilterV2(t *testing.T) {
	engine := setupUsageReportEndpoints(t)
	path := fmt.Sprintf("/api/usage/v2/summary?payer_type=personal&user_id=%d", usageOrgAMember)
	for _, role := range []int{common.RoleRootUser, common.RoleAdminUser} {
		status, body := usageCall(t, engine, usageRootUser, role, path+"&view=platform")
		require.Equal(t, http.StatusOK, status, "role %d: %v", role, body)
		assert.Equal(t, "platform", usageMetaScopeView(t, body))
		assert.Equal(t, float64(15), usageData(body)["summary"].(map[string]any)["consume_quota"])
	}
	for _, caller := range []int{usageOrgAAdmin, usageOrgBMember, usageNoOrgUser} {
		for _, view := range []string{"", "&view=self", "&view=platform"} {
			status, _ := usageCall(t, engine, caller, common.RoleCommonUser, path+view)
			assert.Equal(t, http.StatusForbidden, status, "caller %d, view %q", caller, view)
		}
	}
}

func TestUsageReportAuthorizationMatrix(t *testing.T) {
	engine := setupUsageReportEndpoints(t)
	cases := []struct {
		name   string
		user   int
		role   int
		path   string
		status int
		code   string
		view   string
	}{
		{"root sees the whole platform", usageRootUser, common.RoleRootUser, "/api/usage/summary", http.StatusOK, "", "platform"},
		{"platform user needs an organization before a user", usageRootUser, common.RoleRootUser, "/api/usage/summary?user_id=11", http.StatusBadRequest, "USAGE_ORGANIZATION_REQUIRED", ""},
		{"platform organization must exist", usageRootUser, common.RoleRootUser, "/api/usage/summary?organization_id=999", http.StatusNotFound, "USAGE_ORGANIZATION_NOT_FOUND", ""},
		{"organization admin gets their organization by default", usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary", http.StatusOK, "", "organization"},
		{"organization admin cannot name another organization", usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary?organization_id=2", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"organization admin cannot open the platform view", usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary?view=platform", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"member gets their own usage by default", usageOrgAMember, common.RoleCommonUser, "/api/usage/summary", http.StatusOK, "", "self"},
		{"member cannot open the organization view", usageOrgAMember, common.RoleCommonUser, "/api/usage/summary?view=organization", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"member cannot read another user", usageOrgAMember, common.RoleCommonUser, "/api/usage/summary?view=self&user_id=10", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"member cannot name an organization", usageOrgAMember, common.RoleCommonUser, "/api/usage/summary?organization_id=2", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"user without an organization gets personal usage", usageNoOrgUser, common.RoleCommonUser, "/api/usage/summary", http.StatusOK, "", "self"},
		{"an unknown view is refused", usageOrgAMember, common.RoleCommonUser, "/api/usage/summary?view=everything", http.StatusForbidden, "USAGE_SCOPE_FORBIDDEN", ""},
		{"a reversed time range is refused", usageRootUser, common.RoleRootUser, "/api/usage/summary?start_timestamp=200&end_timestamp=100", http.StatusBadRequest, "USAGE_INVALID_WINDOW", ""},
		{"an oversized page is refused", usageRootUser, common.RoleRootUser, "/api/usage/records?page_size=500", http.StatusBadRequest, "USAGE_INVALID_REQUEST", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := usageCall(t, engine, tc.user, tc.role, tc.path)
			require.Equal(t, tc.status, status, "body: %v", body)
			if tc.code != "" {
				assert.Equal(t, tc.code, body["code"])
				return
			}
			assert.Equal(t, tc.view, string(usageMetaScopeView(t, body)))
		})
	}
}

func usageMetaScopeView(t *testing.T, body map[string]any) string {
	t.Helper()
	meta, _ := usageData(body)["meta"].(map[string]any)
	scope, _ := meta["scope"].(map[string]any)
	view, _ := scope["view"].(string)
	return view
}

func TestUsageReportTotalsFollowTheCallersScope(t *testing.T) {
	engine := setupUsageReportEndpoints(t)

	_, platform := usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/summary")
	assert.Equal(t, float64(234), usageData(platform)["summary"].(map[string]any)["consume_quota"], "all payers: 100+40+15+70+9")

	_, organization := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary")
	assert.Equal(t, float64(140), usageData(organization)["summary"].(map[string]any)["consume_quota"], "organization A pays 100+40")
	assert.Equal(t, float64(2), usageData(organization)["summary"].(map[string]any)["requests"], "two organization-paid requests")

	_, member := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/summary")
	assert.Equal(t, float64(55), usageData(member)["summary"].(map[string]any)["consume_quota"], "own usage: 40 paid by A plus 15 personal")

	_, personal := usageCall(t, engine, usageNoOrgUser, common.RoleCommonUser, "/api/usage/summary")
	assert.Equal(t, float64(9), usageData(personal)["summary"].(map[string]any)["consume_quota"])
}

func TestUsageRecordsExposeOnlyTheWhitelistForEachView(t *testing.T) {
	engine := setupUsageReportEndpoints(t)

	_, platform := usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/records?page_size=100")
	assertKeysExactly(t, usageItemKeys(platform), usageCompanyKeys, usagePlatformKeys)

	_, organization := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/records")
	assertKeysExactly(t, usageItemKeys(organization), usageCompanyKeys)

	_, self := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/records")
	assertKeysExactly(t, usageItemKeys(self), usageCompanyKeys, usageSelfKeys)
}

func TestUsageSelfRecordsNameThePayer(t *testing.T) {
	engine := setupUsageReportEndpoints(t)
	_, self := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/records")
	items, _ := usageData(self)["items"].([]any)
	require.Len(t, items, 2)
	var paidByCompany map[string]any
	for _, raw := range items {
		if item, _ := raw.(map[string]any); item["request_id"] == "a-member" {
			paidByCompany = item
		}
	}
	require.NotNil(t, paidByCompany, "the organization-paid request is in the member records")
	assert.Equal(t, float64(usageOrgA), paidByCompany["billing_organization_id"])
	assert.Equal(t, "Org A", paidByCompany["billing_organization_name"])
}

// A member who leaves the organization keeps the usage they generated while they were in it:
// reports read the payer snapshot on each log, not the membership.
func TestUsageHistoryKeepsDepartedMemberUsage(t *testing.T) {
	engine := setupUsageReportEndpoints(t)
	require.NoError(t, model.DB.Where("user_id = ?", usageOrgAMember).Delete(&model.OrganizationMembership{}).Error)

	_, organization := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary")
	assert.Equal(t, float64(140), usageData(organization)["summary"].(map[string]any)["consume_quota"], "the departed member's 40 stays in organization A's history")

	_, records := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/records")
	var requestIds []string
	items, _ := usageData(records)["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		requestIds = append(requestIds, item["request_id"].(string))
	}
	assert.Contains(t, requestIds, "a-member")
}

// The model filter narrows each caller's own scope. It never reaches another organization, and
// the choices list the models the caller can see in the window.
func TestUsageModelFilterFollowsTheCallersScope(t *testing.T) {
	engine := setupUsageReportEndpoints(t)

	_, platform := usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/summary?model_name=m1")
	assert.Equal(t, float64(219), usageData(platform)["summary"].(map[string]any)["consume_quota"], "m1 across all payers: 100+40+70+9")

	// Organization A paid for m1 only, so its m2 usage is zero.
	_, organization := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/summary?model_name=m2")
	assert.Equal(t, float64(0), usageData(organization)["summary"].(map[string]any)["requests"])

	// The member's personal m2 usage is in their own scope.
	_, member := usageCall(t, engine, usageOrgAMember, common.RoleCommonUser, "/api/usage/summary?model_name=m2")
	assert.Equal(t, float64(15), usageData(member)["summary"].(map[string]any)["consume_quota"])

	_, rootOptions := usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/model-options?model_name=m1")
	assert.Equal(t, []any{"m1", "m2"}, usageData(rootOptions)["models"], "choices ignore the selected model")

	_, organizationOptions := usageCall(t, engine, usageOrgAAdmin, common.RoleCommonUser, "/api/usage/model-options")
	assert.Equal(t, []any{"m1"}, usageData(organizationOptions)["models"], "organization A paid only for m1")

	tooLong := strings.Repeat("m", 256)
	code, _ := usageCall(t, engine, usageRootUser, common.RoleRootUser, "/api/usage/summary?model_name="+tooLong)
	assert.Equal(t, http.StatusBadRequest, code)
}
