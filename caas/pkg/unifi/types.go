package unifi

import (
	"context"
	"net/url"
	"strconv"
)

const PageLimit = 200

type Page[T any] struct {
	Count      int `json:"count"`
	Data       []T `json:"data"`
	Limit      int `json:"limit"`
	Offset     int `json:"offset"`
	TotalCount int `json:"totalCount"`
}

type ListOption struct {
	Offset int
	Limit  int
	Filter string
}

func (o ListOption) query() url.Values {
	q := url.Values{}
	if o.Offset > 0 {
		q.Set("offset", strconv.Itoa(o.Offset))
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Filter != "" {
		q.Set("filter", o.Filter)
	}
	return q
}

func (o ListOption) withQuery(u string) string {
	if q := o.query(); len(q) > 0 {
		return u + "?" + q.Encode()
	}
	return u
}

func Collect[T any](ctx context.Context, list func(context.Context, ListOption) (*Page[T], error)) ([]T, error) {
	var out []T
	for offset := 0; ; {
		p, err := list(ctx, ListOption{Offset: offset, Limit: PageLimit})
		if err != nil {
			return nil, err
		}
		out = append(out, p.Data...)
		offset += len(p.Data)
		if len(p.Data) == 0 || offset >= p.TotalCount {
			return out, nil
		}
	}
}
