package consumer

import (
	"github.com/free5gc/openapi"
	"github.com/free5gc/openapi/models"
	"github.com/free5gc/openapi/udr/DR"
	"github.com/free5gc/pcf/internal/util"
)

// UpdateSessionManagementPolicyData modifies the SM policy data of a subscriber in the UDR
// (Nudr_DataRepository, TS 29.519 clause 5.2.5.3.2): PATCH .../policy-data/ues/{ueId}/sm-data,
// e.g. the remaining allowed usage in "umData".
func (s *nudrService) UpdateSessionManagementPolicyData(uri string, ueId string,
	patch models.Udr_DR_SmPolicyDataPatch,
) (problemDetails *models.ProblemDetails, err error) {
	if uri == "" {
		problemDetail := util.GetProblemDetail("Can't find any UDR which supported to this PCF",
			"UpdateSessionManagementPolicyData Can't find UDR URI")
		return &problemDetail, nil
	}

	ctx, pd, err := s.consumer.Context().GetTokenCtx(models.Nrf_NFMgmt_ServiceName_NUDR_DR, models.Nrf_NFMgmt_NFType_UDR)
	if err != nil {
		return nil, err
	} else if pd != nil {
		return pd, nil
	}

	client := s.getDataSubscription(uri)
	request := DR.UpdateSessionManagementPolicyDataRequest{
		UeId:        &ueId,
		RequestBody: &patch,
	}
	_, err = client.SessionManagementPolicyDataDocumentApi.UpdateSessionManagementPolicyData(ctx, &request)
	if err == nil {
		return nil, nil
	}
	if genericErr, ok := err.(openapi.GenericOpenAPIError); ok {
		if problemDetails, ok := genericErr.Model().(models.ProblemDetails); ok {
			return &problemDetails, nil
		}
	}
	return nil, err
}
