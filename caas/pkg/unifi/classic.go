package unifi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

type ClassicClient struct {
	site string
	url  string
	*UnifiClient
}

func (uc *UnifiClient) Classic(site string) *ClassicClient {
	return &ClassicClient{
		site,
		uc.url + ClassicPath + url.PathEscape(site),
		uc,
	}
}

func (cc *ClassicClient) Do(ctx context.Context, req *http.Request, out any) error {
	var env struct {
		Meta struct {
			RC  string `json:"rc"`
			Msg string `json:"msg"`
		} `json:"meta"`
		Data json.RawMessage `json:"data"`
	}
	if err := cc.UnifiClient.Do(ctx, req, &env); err != nil {
		return err
	}
	if env.Meta.RC != "ok" {
		msg := env.Meta.Msg
		if msg == "" {
			msg = "unknown error"
		}
		return &APIError{Method: req.Method, Path: req.URL.Path, Status: http.StatusOK, Message: msg}
	}
	if out == nil || len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("%s %s: decode data: %w", req.Method, req.URL.Path, err)
	}
	return nil
}

func first[T any](req *http.Request, data []T) (*T, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%s %s: empty response", req.Method, req.URL.Path)
	}
	return &data[0], nil
}

type FirewallGroup struct {
	ID        string   `json:"_id,omitempty"`
	Name      string   `json:"name"`
	GroupType string   `json:"group_type"`
	Members   []string `json:"group_members"`
}

func (cc *ClassicClient) FirewallGroups(ctx context.Context) ([]FirewallGroup, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cc.url+"/rest/firewallgroup", nil)
	if err != nil {
		return nil, err
	}
	var groups []FirewallGroup
	if err := cc.Do(ctx, req, &groups); err != nil {
		return nil, err
	}
	return groups, nil
}

func (cc *ClassicClient) CreateFirewallGroup(ctx context.Context, g *FirewallGroup) (*FirewallGroup, error) {
	req, err := newRequest(ctx, http.MethodPost, cc.url+"/rest/firewallgroup", g)
	if err != nil {
		return nil, err
	}
	var out []FirewallGroup
	if err := cc.Do(ctx, req, &out); err != nil {
		return nil, err
	}
	return first(req, out)
}

type FirewallGroupClient struct {
	groupID string
	url     string
	*ClassicClient
}

func (cc *ClassicClient) FirewallGroup(id string) *FirewallGroupClient {
	return &FirewallGroupClient{
		id,
		cc.url + "/rest/firewallgroup/" + url.PathEscape(id),
		cc,
	}
}

func (fc *FirewallGroupClient) Update(ctx context.Context, g *FirewallGroup) error {
	req, err := newRequest(ctx, http.MethodPut, fc.url, g)
	if err != nil {
		return err
	}
	return fc.Do(ctx, req, nil)
}

func (fc *FirewallGroupClient) Delete(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fc.url, nil)
	if err != nil {
		return err
	}
	return fc.Do(ctx, req, nil)
}

type FirewallRule struct {
	ID                    string   `json:"_id,omitempty"`
	Name                  string   `json:"name"`
	Ruleset               string   `json:"ruleset"`
	RuleIndex             int      `json:"rule_index"`
	Action                string   `json:"action"`
	Enabled               bool     `json:"enabled"`
	Protocol              string   `json:"protocol"`
	ProtocolMatchExcepted bool     `json:"protocol_match_excepted"`
	Logging               bool     `json:"logging"`
	StateEstablished      bool     `json:"state_established"`
	StateInvalid          bool     `json:"state_invalid"`
	StateNew              bool     `json:"state_new"`
	StateRelated          bool     `json:"state_related"`
	IPSec                 string   `json:"ipsec"`
	SrcFirewallGroupIDs   []string `json:"src_firewallgroup_ids"`
	SrcMACAddress         string   `json:"src_mac_address"`
	SrcAddress            string   `json:"src_address"`
	SrcNetworkconfID      string   `json:"src_networkconf_id"`
	SrcNetworkconfType    string   `json:"src_networkconf_type"`
	DstFirewallGroupIDs   []string `json:"dst_firewallgroup_ids"`
	DstAddress            string   `json:"dst_address"`
	DstNetworkconfID      string   `json:"dst_networkconf_id"`
	DstNetworkconfType    string   `json:"dst_networkconf_type"`
	DstPort               string   `json:"dst_port"`
	ICMPTypename          string   `json:"icmp_typename"`
}

func (cc *ClassicClient) FirewallRules(ctx context.Context) ([]FirewallRule, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cc.url+"/rest/firewallrule", nil)
	if err != nil {
		return nil, err
	}
	var rules []FirewallRule
	if err := cc.Do(ctx, req, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func (cc *ClassicClient) CreateFirewallRule(ctx context.Context, r *FirewallRule) (*FirewallRule, error) {
	req, err := newRequest(ctx, http.MethodPost, cc.url+"/rest/firewallrule", r)
	if err != nil {
		return nil, err
	}
	var out []FirewallRule
	if err := cc.Do(ctx, req, &out); err != nil {
		return nil, err
	}
	return first(req, out)
}

type FirewallRuleClient struct {
	ruleID string
	url    string
	*ClassicClient
}

func (cc *ClassicClient) FirewallRule(id string) *FirewallRuleClient {
	return &FirewallRuleClient{
		id,
		cc.url + "/rest/firewallrule/" + url.PathEscape(id),
		cc,
	}
}

func (fc *FirewallRuleClient) Update(ctx context.Context, r *FirewallRule) error {
	req, err := newRequest(ctx, http.MethodPut, fc.url, r)
	if err != nil {
		return err
	}
	return fc.Do(ctx, req, nil)
}

func (fc *FirewallRuleClient) Delete(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fc.url, nil)
	if err != nil {
		return err
	}
	return fc.Do(ctx, req, nil)
}
