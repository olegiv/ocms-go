// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Stream large bodies without allocating a full upload in the test.
type zeroBody struct{}

func (zeroBody) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestAPIv2RequestBodyLimits(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		method, contentType string
		size, limit         int64 // zero limit means the whole body must pass
	}{
		{http.MethodGet, "application/json", mib + 1, 0},
		{http.MethodHead, "", mib + 1, 0},
		{http.MethodPost, "application/json", mib, 0},
		{http.MethodPost, "application/json", mib + 1, mib},
		{http.MethodPut, "application/x-www-form-urlencoded", mib + 1, mib},
		{http.MethodPatch, "", mib + 1, mib},
		{http.MethodDelete, "", mib + 1, mib},
		{http.MethodPost, "multipart/form-data; boundary=test", 100*mib + 1, 100 * mib},
	} {
		req := httptest.NewRequest(tc.method, "/api/v2/pages", io.LimitReader(zeroBody{}, tc.size))
		req.Header.Set("Content-Type", tc.contentType)
		var n int64
		var err error
		next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			n, err = io.Copy(io.Discard, r.Body)
		})
		limitAPIv2RequestBody(next).ServeHTTP(httptest.NewRecorder(), req)
		if tc.limit == 0 {
			if err != nil || n != tc.size {
				t.Errorf("%s %q: read %d bytes with %v, want %d", tc.method, tc.contentType, n, err, tc.size)
			}
			continue
		}
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) || tooLarge.Limit != tc.limit || n != tc.limit {
			t.Errorf("%s %q: read %d bytes with %v, want limit %d", tc.method, tc.contentType, n, err, tc.limit)
		}
	}
}
