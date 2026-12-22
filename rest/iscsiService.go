package rest

import (
	"context"
	"fmt"
	"github.com/netapp/ontap-mcp/ontap"
	"net/http"
	"net/url"
)

func (c *Client) CreateIscsiService(ctx context.Context, iscsiService ontap.IscsiService) error {
	var (
		statusCode int
	)
	responseHeaders := http.Header{}

	builder := c.baseRequestBuilder(`/api/protocols/san/iscsi/services`, &statusCode, responseHeaders).
		BodyJSON(iscsiService)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}

func (c *Client) UpdateIscsiService(ctx context.Context, svmName string, iscsiService ontap.IscsiService) error {
	var (
		statusCode int
		iscsiSr    ontap.GetData
	)

	responseHeaders := http.Header{}

	params := url.Values{}
	params.Set("svm.name", svmName)

	builder := c.baseRequestBuilder(`/api/protocols/san/iscsi/services`, &statusCode, responseHeaders).
		Params(params).
		ToJSON(&iscsiSr)

	err := c.buildAndExecuteRequest(ctx, builder)

	if err != nil {
		return err
	}

	if iscsiSr.NumRecords == 0 || len(iscsiSr.Records) == 0 {
		return fmt.Errorf("failed to get detail of iscsi service in svm %s because it does not exist", svmName)
	}

	if iscsiSr.NumRecords != 1 {
		return fmt.Errorf("failed to get iscsi service on svm=%s because there are %d matching records",
			svmName, iscsiSr.NumRecords)
	}

	builder = c.baseRequestBuilder(`/api/protocols/san/iscsi/services/`+iscsiSr.Records[0].Svm.UUID, &statusCode, responseHeaders).
		BodyJSON(iscsiService).
		Patch()

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}

func (c *Client) DeleteIscsiService(ctx context.Context, svmName string) error {
	var (
		statusCode int
		iscsiSr    ontap.GetData
	)

	responseHeaders := http.Header{}

	params := url.Values{}
	params.Set("svm.name", svmName)

	builder := c.baseRequestBuilder(`/api/protocols/san/iscsi/services`, &statusCode, responseHeaders).
		Params(params).
		ToJSON(&iscsiSr)

	err := c.buildAndExecuteRequest(ctx, builder)

	if err != nil {
		return err
	}

	if iscsiSr.NumRecords == 0 || len(iscsiSr.Records) == 0 {
		return fmt.Errorf("failed to get detail of iscsi service in svm %s because it does not exist", svmName)
	}

	if iscsiSr.NumRecords != 1 {
		return fmt.Errorf("failed to get iscsi service on svm=%s because there are %d matching records",
			svmName, iscsiSr.NumRecords)
	}

	builder = c.baseRequestBuilder(`/api/protocols/san/iscsi/services/`+iscsiSr.Records[0].Svm.UUID, &statusCode, responseHeaders).
		Delete()

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}

func (c *Client) CreateNetworkIPInterface(ctx context.Context, nwInterface ontap.NetworkIPInterface) error {
	var (
		statusCode int
	)
	responseHeaders := http.Header{}

	builder := c.baseRequestBuilder(`/api/network/ip/interfaces`, &statusCode, responseHeaders).
		BodyJSON(nwInterface)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}

// NetworkIPInterfaceSelector identifies an existing network IP interface. Name, IPAddress, or both
// may be set; SVM narrows an svm-scoped lookup.
type NetworkIPInterfaceSelector struct {
	Scope     string
	Name      string
	SVM       string
	IPAddress string
}

func (s NetworkIPInterfaceSelector) String() string {
	switch {
	case s.Name == "":
		return "ip address " + s.IPAddress
	case s.IPAddress == "":
		return "name " + s.Name
	default:
		return "name " + s.Name + " and ip address " + s.IPAddress
	}
}

// lookupNetworkIPInterface returns the UUID of the one interface that matches sel.
func (c *Client) lookupNetworkIPInterface(ctx context.Context, sel NetworkIPInterfaceSelector) (string, error) {
	var (
		statusCode    int
		interfaceData ontap.GetData
	)

	params := url.Values{}
	if sel.Name != "" {
		params.Set("name", sel.Name)
	}
	if sel.IPAddress != "" {
		params.Set("ip.address", sel.IPAddress)
	}
	params.Set("scope", sel.Scope)
	if sel.SVM != "" {
		params.Set("svm.name", sel.SVM)
	}

	builder := c.baseRequestBuilder(`/api/network/ip/interfaces`, &statusCode, http.Header{}).
		Params(params).
		ToJSON(&interfaceData)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return "", err
	}

	if interfaceData.NumRecords == 0 || len(interfaceData.Records) == 0 {
		return "", fmt.Errorf("failed to get detail of network interface %s because it does not exist", sel)
	}

	if interfaceData.NumRecords > 1 {
		return "", fmt.Errorf("multiple network interfaces found with %s; please specify additional filters", sel)
	}

	return interfaceData.Records[0].UUID, nil
}

func (c *Client) UpdateNetworkIPInterface(ctx context.Context, sel NetworkIPInterfaceSelector, nwInterface ontap.NetworkIPInterface) error {
	uuid, err := c.lookupNetworkIPInterface(ctx, sel)
	if err != nil {
		return err
	}

	var statusCode int
	builder := c.baseRequestBuilder(`/api/network/ip/interfaces/`+uuid, &statusCode, http.Header{}).
		BodyJSON(nwInterface).
		Patch()

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}

func (c *Client) DeleteNetworkIPInterface(ctx context.Context, sel NetworkIPInterfaceSelector) error {
	uuid, err := c.lookupNetworkIPInterface(ctx, sel)
	if err != nil {
		return err
	}

	var statusCode int
	builder := c.baseRequestBuilder(`/api/network/ip/interfaces/`+uuid, &statusCode, http.Header{}).
		Delete()

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.checkStatus(statusCode)
}
