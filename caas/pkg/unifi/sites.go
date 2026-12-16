package unifi

import (
	"context"
	"net/http"
	"net/url"
)

type Site struct {
	ID                string `json:"id"`
	InternalReference string `json:"internalReference"`
	Name              string `json:"name"`
}

type Sites = Page[Site]

func (uc *UnifiClient) Sites(ctx context.Context, opts ListOption) (*Sites, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opts.withQuery(uc.url+IntegrationPath+"/sites"), nil)
	if err != nil {
		return nil, err
	}
	var sites Sites
	if err := uc.Do(ctx, req, &sites); err != nil {
		return nil, err
	}
	return &sites, nil
}

type SiteClient struct {
	siteID string
	url    string
	*UnifiClient
}

func (uc *UnifiClient) Site(id string) *SiteClient {
	return &SiteClient{
		id,
		uc.url + IntegrationPath + "/sites/" + url.PathEscape(id),
		uc,
	}
}
