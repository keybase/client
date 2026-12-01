// Copyright 2015 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

package keybase

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/keybase/go-logging"
)

var testLog = &logging.Logger{Module: "test"}

// TestMain sends reports to the kbweb that CI runs (KEYBASE_SERVER_URI), so test
// runs never post to production. Without that variable, reports go to a local stub.
func TestMain(m *testing.M) {
	base := os.Getenv("KEYBASE_SERVER_URI")
	var stub *httptest.Server
	if base == "" {
		stub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintln(w, "{}")
		}))
		base = stub.URL
	}
	prefix := base + "/_/api/1.0/pkg/"
	reportEndpoints = endpoints{
		update:  prefix + "update.json",
		action:  prefix + "act.json",
		success: prefix + "success.json",
		err:     prefix + "error.json",
	}
	code := m.Run()
	if stub != nil {
		stub.Close()
	}
	os.Exit(code)
}

func newServer(updateJSON string) *httptest.Server {
	return newServerWithDelay(updateJSON, 0)
}

func newServerWithDelay(updateJSON string, delay time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, updateJSON)
	}))
}

func newServerForError(err error) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, err.Error(), 500)
	}))
}
