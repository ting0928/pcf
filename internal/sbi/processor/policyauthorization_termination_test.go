package processor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/h2non/gock"
	"github.com/stretchr/testify/require"

	"github.com/free5gc/openapi"
	"github.com/free5gc/openapi/models"
	pcf_context "github.com/free5gc/pcf/internal/context"
	"github.com/free5gc/pcf/internal/sbi/consumer"
	"github.com/free5gc/pcf/pkg/factory"
)

// AF session termination initiated by the PCF (TS 29.514 clause 4.2.5.3) and the access network
// information requested at its deletion (TS 29.514 clause 4.2.4.6).

var terminationTestUeLoc = &models.UserLocation{NrLocation: &models.NrLocation{
	Tai:  &models.Tai{PlmnId: &models.PlmnId{Mcc: "208", Mnc: "93"}, Tac: "000001"},
	Ncgi: &models.Ncgi{PlmnId: &models.PlmnId{Mcc: "208", Mnc: "93"}, NrCellId: "000000010"},
	UeLocationTimestamp: func() *time.Time {
		ts := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
		return &ts
	}(),
}}

const settlementTestUdrURI = "http://udr.example"

type settlementTestApp struct {
	cfg *factory.Config
	ctx *pcf_context.PCFContext
}

func (a *settlementTestApp) Config() *factory.Config          { return a.cfg }
func (a *settlementTestApp) Context() *pcf_context.PCFContext { return a.ctx }
func (a *settlementTestApp) CancelContext() context.Context   { return context.Background() }

type settlementTestPCF struct {
	cfg      *factory.Config
	ctx      *pcf_context.PCFContext
	consumer *consumer.Consumer
}

func (p *settlementTestPCF) Config() *factory.Config          { return p.cfg }
func (p *settlementTestPCF) Context() *pcf_context.PCFContext { return p.ctx }
func (p *settlementTestPCF) Consumer() *consumer.Consumer     { return p.consumer }
func (p *settlementTestPCF) SetLogEnable(bool)                {}
func (p *settlementTestPCF) SetLogLevel(string)               {}
func (p *settlementTestPCF) SetReportCaller(bool)             {}
func (p *settlementTestPCF) Start()                           {}
func (p *settlementTestPCF) Terminate()                       {}

func newFinalSettlementTest(t *testing.T) (*Processor, *pcf_context.UeContext,
	*pcf_context.UeSmPolicyData, string) {
	t.Helper()
	cfg := &factory.Config{Configuration: &factory.Configuration{}}
	ctx := &pcf_context.PCFContext{}
	udrConsumer, err := consumer.NewConsumer(&settlementTestApp{cfg: cfg, ctx: ctx})
	require.NoError(t, err)
	p := &Processor{PCF: &settlementTestPCF{cfg: cfg, ctx: ctx, consumer: udrConsumer}}

	const supi = "imsi-208930000001241"
	ue, err := pcf_context.NewUeContext(supi)
	require.NoError(t, err)
	ue.UdrUri = settlementTestUdrURI
	const policyKey = supi + "-1"
	policy := &pcf_context.UeSmPolicyData{
		PcfUe: ue,
		SmPolicyData: &models.Udr_DR_SmPolicyData{
			UmDataLimits: map[string]models.Udr_DR_UsageMonDataLimit{
				"umc-limit-1": {UsageLimit: &models.Nef_UsageThreshold{TotalVolume: testLimit}},
			},
			UmData: map[string]models.Udr_DR_UsageMonData{
				"umc-limit-1": {
					AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: testLimit / 2},
				},
			},
		},
		PolicyContext: &models.Pcf_SMPolCtrl_SmPolicyContextData{
			Supi: supi, PduSessionId: 1, Dnn: "internet", SliceInfo: &models.Snssai{Sst: 1},
		},
		PolicyDecision: &models.Pcf_SMPolCtrl_SmPolicyDecision{},
	}
	policy.PolicyResourceID = ue.NewSmPolicyResourceID(policy.PolicyContext.PduSessionId)
	ue.StoreSmPolicy(policyKey, policy)
	ctx.UePool.Store(supi, ue)
	t.Cleanup(func() { ctx.UePool.Delete(supi) })
	return p, ue, policy, policy.PolicyResourceID
}

// terminateWithAni terminates the SM policy of the AF session as the SMF does when the PDU session
// is released, providing the access network information, and checks the AF is asked to delete it.
func terminateWithAni(t *testing.T, p *Processor, appSession *pcf_context.AppSessionData) {
	t.Helper()
	openapi.InterceptInnerHttp2Client(t, false)
	t.Cleanup(gock.Off)
	appSession.AppSessionContext.AscReqData.NotifUri = aniTestAfURL
	var termination models.Pcf_PolAuth_TerminationInfo
	gock.New(aniTestAfURL).Post("/terminate").
		AddMatcher(func(req *http.Request, _ *gock.Request) (bool, error) {
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				return false, err
			}
			return true, json.Unmarshal(raw, &termination)
		}).Reply(http.StatusNoContent)

	p.terminateAppSessions(appSession.SmPolicyData, &models.Pcf_SMPolCtrl_SmPolicyDeleteData{
		UserLocationInfo: terminationTestUeLoc,
		UeTimeZone:       "+08:00",
		ServingNetwork:   &models.PlmnIdNid{Mcc: "208", Mnc: "93"},
	})

	require.True(t, gock.IsDone(), "expected the AF to be asked to delete the AF session")
	require.Equal(t, models.Pcf_PolAuth_TerminationCause_PDU_SESSION_TERMINATION, termination.TermCause)
	require.True(t, appSession.Terminated())
}

func requireAppSessionRemoved(t *testing.T) {
	t.Helper()
	_, inPool := pcf_context.GetSelf().AppSessionPool.Load(aniTestAppSessionID)
	require.False(t, inPool)
}

// The AF session is kept after the termination, so that the AF deleting it receives the access
// network information provided by the SMF at the termination of the PDU session.
func TestTerminatedAppSessionDeletionReturnsAni(t *testing.T) {
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	terminateWithAni(t, p, appSession)

	// Only the deletion is accessible.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	p.HandleModAppSessionContext(c, aniTestAppSessionID, models.Pcf_PolAuth_AppSessionContextUpdateData{})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = deleteWithAni(t, p, models.Pcf_PolAuth_RequiredAccessInfo_USER_LOCATION,
		models.Pcf_PolAuth_RequiredAccessInfo_UE_TIME_ZONE)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp models.Pcf_PolAuth_AppSessionContext
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.EvsNotif)
	require.Equal(t, []models.Pcf_PolAuth_AfEventNotification{{Event: models.Pcf_PolAuth_AfEvent_ANI_REPORT}},
		resp.EvsNotif.EvNotifs)
	require.Equal(t, terminationTestUeLoc, resp.EvsNotif.UeLoc)
	require.Equal(t, "+08:00", resp.EvsNotif.UeTimeZone)
	require.Nil(t, resp.EvsNotif.PlmnId, "the serving PLMN is only provided without location")
	require.NotEmpty(t, resp.EvsNotif.EvSubsUri)
	requireAppSessionRemoved(t)

	// Deleted once.
	w = deleteWithAni(t, p, models.Pcf_PolAuth_RequiredAccessInfo_USER_LOCATION)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestTerminatedAppSessionDeletionSmfWithoutNetLoc(t *testing.T) {
	p, appSession := newAniTestSession(t, netLocSuppFeat, noNetLocSuppFeat)
	terminateWithAni(t, p, appSession)

	w := deleteWithAni(t, p, models.Pcf_PolAuth_RequiredAccessInfo_USER_LOCATION)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp models.Pcf_PolAuth_AppSessionContext
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.EvsNotif)
	require.Equal(t, models.Pcf_SMPolCtrl_NetLocAccessSupport_ANR_NOT_SUPPORTED, resp.EvsNotif.NoNetLocSupp)
	require.Nil(t, resp.EvsNotif.UeLoc)
	requireAppSessionRemoved(t)
}

func TestTerminatedAppSessionDeletionWithoutAniRequest(t *testing.T) {
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	terminateWithAni(t, p, appSession)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	p.HandleDeleteAppSessionContext(c, aniTestAppSessionID, nil)
	c.Writer.WriteHeaderNow()

	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	requireAppSessionRemoved(t)
}

// An invalid request leaves the terminated AF session for a valid deletion.
func TestTerminatedAppSessionInvalidDeletion(t *testing.T) {
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	terminateWithAni(t, p, appSession)

	w := deleteWithAni(t, p) // ANI_REPORT without reqAnis

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.True(t, appSession.Terminated())
	w = deleteWithAni(t, p, models.Pcf_PolAuth_RequiredAccessInfo_UE_TIME_ZONE)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireAppSessionRemoved(t)
}

// A terminated AF session not deleted by the AF is removed after a while.
func TestTerminatedAppSessionCleanup(t *testing.T) {
	timeout := appSessionTerminationTimeout
	appSessionTerminationTimeout = 20 * time.Millisecond
	t.Cleanup(func() { appSessionTerminationTimeout = timeout })
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	terminateWithAni(t, p, appSession)

	require.Eventually(t, func() bool {
		_, inPool := pcf_context.GetSelf().AppSessionPool.Load(aniTestAppSessionID)
		return !inPool
	}, 2*time.Second, 10*time.Millisecond)
	require.False(t, appSession.Terminated())
}

// An AF session the AF is deleting while waiting for the access network information gets the one
// provided at the termination of the PDU session; it is not asked to delete it again.
func TestTerminationResumesDeletionWaitingForAni(t *testing.T) {
	openapi.InterceptInnerHttp2Client(t, false)
	t.Cleanup(gock.Off)
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	appSession.AppSessionContext.AscReqData.NotifUri = aniTestAfURL
	aniReport, ok := appSession.MarkDeleting(true)
	require.True(t, ok)

	p.terminateAppSessions(appSession.SmPolicyData, &models.Pcf_SMPolCtrl_SmPolicyDeleteData{
		UeTimeZone: "+08:00",
	})

	select {
	case reported := <-aniReport:
		require.Equal(t, "+08:00", reported.UeTimeZone)
	case <-time.After(time.Second):
		t.Fatal("expected the access network information")
	}
	require.False(t, gock.HasUnmatchedRequest(), "the AF is already deleting the AF session")
	require.False(t, appSession.Terminated())
}

func TestAccessNetworkInfoAtTermination(t *testing.T) {
	netLoc := &pcf_context.UeSmPolicyData{
		PolicyDecision: &models.Pcf_SMPolCtrl_SmPolicyDecision{SuppFeat: netLocSuppFeat},
	}
	noNetLoc := &pcf_context.UeSmPolicyData{
		PolicyDecision: &models.Pcf_SMPolCtrl_SmPolicyDecision{SuppFeat: noNetLocSuppFeat},
	}
	data := &models.Pcf_SMPolCtrl_SmPolicyDeleteData{UeTimeZone: "+08:00"}

	require.Equal(t, &models.Pcf_PolAuth_EventsNotification{UeTimeZone: "+08:00"},
		accessNetworkInfoAtTermination(netLoc, data))
	require.Nil(t, accessNetworkInfoAtTermination(noNetLoc, data))
	require.Nil(t, accessNetworkInfoAtTermination(netLoc, nil))
	require.Nil(t, accessNetworkInfoAtTermination(netLoc, &models.Pcf_SMPolCtrl_SmPolicyDeleteData{}))
}

// An AF session the AF is deleting is not requested to be deleted again, whatever the PCF terminates
// it for (e.g. all its PCC rules failing). An AF session terminated by the PCF is.
func TestAppSessionTerminationSkipsAppSessionBeingDeleted(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(*pcf_context.AppSessionData)
		sent bool
	}{
		{name: "active", mark: func(*pcf_context.AppSessionData) {}, sent: true},
		{name: "being deleted", mark: func(appSession *pcf_context.AppSessionData) {
			_, ok := appSession.MarkDeleting(false)
			require.True(t, ok)
		}, sent: false},
		{name: "terminated", mark: func(appSession *pcf_context.AppSessionData) {
			require.True(t, appSession.MarkTerminated(nil, time.Minute, func() {}))
			t.Cleanup(func() { appSession.TakeTermination() })
		}, sent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
			openapi.InterceptInnerHttp2Client(t, false)
			gock.Flush()
			t.Cleanup(gock.Off)
			appSession.AppSessionContext.AscReqData.NotifUri = aniTestAfURL
			sent := false
			gock.New(aniTestAfURL).Post("/terminate").
				AddMatcher(func(*http.Request, *gock.Request) (bool, error) {
					sent = true
					return true, nil
				}).Reply(http.StatusNoContent)
			tc.mark(appSession)

			p.SendAppSessionTermination(appSession, models.Pcf_PolAuth_TerminationInfo{
				TermCause: models.Pcf_PolAuth_TerminationCause_ALL_SDF_DEACTIVATION,
			})

			require.Equal(t, tc.sent, sent)
		})
	}
}
func TestStaleSmPolicyDeleteDoesNotDeleteReplacement(t *testing.T) {
	p, appSession := newAniTestSession(t, netLocSuppFeat, netLocSuppFeat)
	oldUe := appSession.SmPolicyData.PcfUe
	staleID := oldUe.NewSmPolicyResourceID(appSession.SmPolicyData.PolicyContext.PduSessionId)

	replacementUe, err := pcf_context.NewUeContext(aniTestSupi)
	require.NoError(t, err)
	replacement := &pcf_context.UeSmPolicyData{
		PcfUe:          replacementUe,
		PolicyContext:  appSession.SmPolicyData.PolicyContext,
		PolicyDecision: appSession.SmPolicyData.PolicyDecision,
	}
	replacement.PolicyResourceID = replacementUe.NewSmPolicyResourceID(
		replacement.PolicyContext.PduSessionId)
	replacementUe.StoreSmPolicy(aniTestSmPolicyID, replacement)
	pcf_context.GetSelf().UePool.Store(aniTestSupi, replacementUe)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	p.HandleDeleteSmPolicyContextRequest(c, staleID, nil)

	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Same(t, replacement, replacementUe.LoadSmPolicy(aniTestSmPolicyID))
}
func TestSmPolicyDeleteSettlesUsageBeforeDelete(t *testing.T) {
	openapi.InterceptInnerHttp2Client(t, false)
	t.Cleanup(gock.Off)
	p, ue, policy, policyID := newFinalSettlementTest(t)
	const tail = int64(1000800)
	deleteData := &models.Pcf_SMPolCtrl_SmPolicyDeleteData{
		AccuUsageReports: []models.Pcf_SMPolCtrl_AccuUsageReport{
			{RefUmIds: "umc-limit-1", VolUsage: tail},
		},
	}

	var patches []models.Udr_DR_SmPolicyDataPatch
	capturePatch := func(req *http.Request, _ *gock.Request) (bool, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return false, err
		}
		var patch models.Udr_DR_SmPolicyDataPatch
		if err := json.Unmarshal(body, &patch); err != nil {
			return false, err
		}
		patches = append(patches, patch)
		return true, nil
	}
	gock.New(settlementTestUdrURI).Patch("/.*").
		AddMatcher(capturePatch).ReplyError(errors.New("ambiguous UDR response"))
	gock.New(settlementTestUdrURI).Patch("/.*").
		AddMatcher(capturePatch).Reply(http.StatusNoContent)
	gock.New(settlementTestUdrURI).Delete("/.*").Reply(http.StatusNoContent)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	p.HandleDeleteSmPolicyContextRequest(c, policyID, deleteData)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	_, retained := ue.LoadSmPolicyByResourceID(policyID)
	require.Same(t, policy, retained)
	require.Equal(t, int64(testLimit/2), policy.SmPolicyData.UmData["umc-limit-1"].AllowedUsage.TotalVolume)

	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	p.HandleDeleteSmPolicyContextRequest(c, policyID, deleteData)
	require.Equal(t, http.StatusNoContent, c.Writer.Status(), w.Body.String())
	require.Len(t, patches, 2)
	for _, patch := range patches {
		require.Equal(t, testLimit/2-tail,
			patch.UmData["umc-limit-1"].AllowedUsage.TotalVolume)
	}
	require.Equal(t, testLimit/2-tail,
		policy.SmPolicyData.UmData["umc-limit-1"].AllowedUsage.TotalVolume)

	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	p.HandleDeleteSmPolicyContextRequest(c, policyID, deleteData)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Len(t, patches, 2)
	require.True(t, gock.IsDone(), "expected both PATCH requests and influence cleanup")
}

func TestSmPolicyUsageFailureLeavesDeleteRetryTarget(t *testing.T) {
	openapi.InterceptInnerHttp2Client(t, false)
	t.Cleanup(gock.Off)
	p, ue, policy, policyID := newFinalSettlementTest(t)
	policy.PolicyDecision = &models.Pcf_SMPolCtrl_SmPolicyDecision{
		SessRules: map[string]*models.Pcf_SMPolCtrl_SessionRule{
			"SessRuleId-1": {SessRuleId: "SessRuleId-1", RefUmData: "umc-limit-1"},
		},
		UmDecs: map[string]*models.Pcf_SMPolCtrl_UsageMonitoringData{
			"umc-limit-1": {UmId: "umc-limit-1", VolumeThreshold: testLimit / 2},
		},
	}
	report := models.Pcf_SMPolCtrl_AccuUsageReport{RefUmIds: "umc-limit-1", VolUsage: 1000800}
	before, err := snapshotSmPolicyDecision(policy.PolicyDecision)
	require.NoError(t, err)

	gock.New(settlementTestUdrURI).Patch("/.*").
		ReplyError(errors.New("ambiguous UDR response"))
	require.Error(t, p.handleAccumulatedUsage(policy, policyID, []models.Pcf_SMPolCtrl_AccuUsageReport{report}, before))
	require.Equal(t, int64(testLimit/2),
		policy.SmPolicyData.UmData["umc-limit-1"].AllowedUsage.TotalVolume)

	var patch models.Udr_DR_SmPolicyDataPatch
	gock.New(settlementTestUdrURI).Patch("/.*").
		AddMatcher(func(req *http.Request, _ *gock.Request) (bool, error) {
			body, readErr := io.ReadAll(req.Body)
			if readErr != nil {
				return false, readErr
			}
			return true, json.Unmarshal(body, &patch)
		}).Reply(http.StatusNoContent)
	gock.New(settlementTestUdrURI).Delete("/.*").Reply(http.StatusNoContent)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	p.HandleDeleteSmPolicyContextRequest(c, policyID,
		&models.Pcf_SMPolCtrl_SmPolicyDeleteData{AccuUsageReports: []models.Pcf_SMPolCtrl_AccuUsageReport{report}})
	require.Equal(t, http.StatusNoContent, c.Writer.Status(), w.Body.String())
	require.Equal(t, int64(testLimit/2)-report.VolUsage,
		patch.UmData["umc-limit-1"].AllowedUsage.TotalVolume)
	_, deleted := ue.LoadSmPolicyByResourceID(policyID)
	require.Nil(t, deleted)
}
