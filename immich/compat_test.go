package immich

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/simulot/immich-go/internal/assets"
)

func newCompatTestClient(t *testing.T, server *httptest.Server, version string) *ImmichClient {
	t.Helper()
	ic, err := NewImmichClient(server.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	if version != "" {
		v, err := semver.NewVersion(version)
		if err != nil {
			t.Fatal(err)
		}
		ic.serverVersion = v
	}
	return ic
}

func TestUpdateAssetUsesVersionedHTTPMethod(t *testing.T) {
	for _, tc := range []struct {
		version string
		method  string
	}{
		{version: "2.6.0", method: http.MethodPut},
		{version: "3.4.3", method: http.MethodPut},
		{version: "4.0.1", method: http.MethodPatch},
	} {
		t.Run(tc.version, func(t *testing.T) {
			var method, contentType string
			var body []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				contentType = r.Header.Get("Content-Type")
				body, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"asset-id"}`))
			}))
			defer server.Close()

			ic := newCompatTestClient(t, server, tc.version)
			if _, err := ic.UpdateAsset(context.Background(), "asset-id", UpdAssetField{Description: "updated"}); err != nil {
				t.Fatal(err)
			}
			if method != tc.method {
				t.Fatalf("method = %s, want %s", method, tc.method)
			}
			if contentType != "application/json" {
				t.Fatalf("content type = %q, want application/json", contentType)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			if payload["description"] != "updated" {
				t.Fatalf("unexpected payload: %s", body)
			}
			if _, exists := payload["isArchived"]; exists {
				t.Fatalf("isArchived must not be sent on v4: %s", body)
			}
		})
	}
}

func TestUpdateAssetV4MapsArchivedToVisibility(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("method = %s, want PATCH", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"asset-id"}`))
	}))
	defer server.Close()

	ic := newCompatTestClient(t, server, "4.0.1")
	if _, err := ic.UpdateAsset(context.Background(), "asset-id", UpdAssetField{IsArchived: true}); err != nil {
		t.Fatal(err)
	}
	if payload["visibility"] != "archive" {
		t.Fatalf("visibility = %v, want archive (%v)", payload["visibility"], payload)
	}
	if _, exists := payload["isArchived"]; exists {
		t.Fatalf("isArchived must not be sent on v4: %v", payload)
	}
}

func TestUpdateAssetsUsesV4Visibility(t *testing.T) {
	for _, tc := range []struct {
		version      string
		method       string
		wantVis      string
		legacyFields bool
	}{
		{version: "4.0.1", method: http.MethodPatch, wantVis: "archive"},
		{version: "4.0.1", method: http.MethodPatch, wantVis: "timeline"},
		{version: "3.4.3", method: http.MethodPut, wantVis: "archive"},
		{version: "2.6.0", method: http.MethodPut, legacyFields: true},
	} {
		name := tc.version + "/" + tc.method + "/" + tc.wantVis
		t.Run(name, func(t *testing.T) {
			var method string
			var payload map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				_ = json.NewDecoder(r.Body).Decode(&payload)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()

			ic := newCompatTestClient(t, server, tc.version)
			archived := tc.wantVis == "archive" || (tc.legacyFields)
			if err := ic.UpdateAssets(context.Background(), []string{"a"}, archived, true, 1, 2, false, ""); err != nil {
				t.Fatal(err)
			}
			if method != tc.method {
				t.Fatalf("method = %s, want %s", method, tc.method)
			}
			if tc.legacyFields {
				if payload["isArchived"] != true {
					t.Fatalf("v2 payload must contain isArchived: %v", payload)
				}
				return
			}
			if payload["visibility"] != tc.wantVis {
				t.Fatalf("visibility = %v, want %s (%v)", payload["visibility"], tc.wantVis, payload)
			}
			if _, exists := payload["isArchived"]; exists {
				t.Fatalf("isArchived must not be sent on v3/v4: %v", payload)
			}
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request must not be sent for unsupported stack changes")
	}))
	defer server.Close()
	ic := newCompatTestClient(t, server, "4.0.1")
	if err := ic.UpdateAssets(context.Background(), []string{"a"}, false, false, 0, 0, true, ""); err == nil {
		t.Fatal("expected stack changes to be rejected on v4")
	}
}

func TestSearchMetadataCursorUsesStructuredRequest(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests = append(requests, payload)
		w.Header().Set("Content-Type", "application/json")
		if len(requests) == 1 {
			_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"a"}],"nextCursor":"cursor-1","nextPage":null}}`))
			return
		}
		_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"b"}],"nextCursor":null,"nextPage":null}}`))
	}))
	defer server.Close()

	ic := newCompatTestClient(t, server, "4.0.1")
	query := &SearchMetadataQuery{Visibility: assets.VisibilityTimeline, Order: "asc", WithExif: true}
	var ids []string
	err := ic.callSearchMetadata(context.Background(), query, func(asset *Asset) error {
		ids = append(ids, asset.ID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "a,b" {
		t.Fatalf("ids = %v, want [a b]", ids)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}

	first := requests[0]
	for _, forbidden := range []string{"page", "order", "visibility", "takenBefore", "takenAfter", "albumIds"} {
		if _, exists := first[forbidden]; exists {
			t.Fatalf("first request must not contain deprecated flat field %q: %v", forbidden, first)
		}
	}
	if _, exists := first["cursor"]; exists {
		t.Fatalf("first request must omit cursor: %v", first)
	}
	if first["size"] != float64(1000) {
		t.Fatalf("size = %v, want 1000", first["size"])
	}
	orderBy, _ := first["orderBy"].(map[string]any)
	if orderBy["field"] != "fileCreatedAt" || orderBy["direction"] != "asc" {
		t.Fatalf("unexpected orderBy: %v", first["orderBy"])
	}
	filter, _ := first["filter"].(map[string]any)
	visibility, _ := filter["visibility"].(map[string]any)
	if visibility["eq"] != "timeline" {
		t.Fatalf("unexpected visibility filter: %v", filter["visibility"])
	}
	trashed, _ := filter["trashedAt"].(map[string]any)
	if value, exists := trashed["eq"]; !exists || value != nil {
		t.Fatalf("non-trashed query must use trashedAt.eq = null, got %v", filter["trashedAt"])
	}

	second := requests[1]
	if second["cursor"] != "cursor-1" {
		t.Fatalf("second request cursor = %v, want cursor-1", second["cursor"])
	}
	if _, exists := second["page"]; exists {
		t.Fatalf("cursor request must not include page: %v", second)
	}
}

func TestMetadataSearchFilterMapping(t *testing.T) {
	filter := buildMetadataSearchFilter(&SearchMetadataQuery{
		Visibility:       assets.VisibilityArchive,
		IsFavorite:       true,
		IsNotInAlbum:     true,
		AlbumIds:         []string{"album"},
		TagIds:           []string{"tag"},
		PersonIds:        []string{"person"},
		Make:             "Canon",
		Model:            "EOS",
		Country:          "DE",
		State:            "BY",
		City:             "Munich",
		TakenAfter:       "2020-01-01T00:00:00.000Z",
		TakenBefore:      "2020-12-31T23:59:59.999Z",
		TrashedAfter:     "0001-01-01T00:00:00.000Z",
		TrashedBefore:    "2021-01-01T00:00:00.000Z",
		Rating:           4,
		Checksum:         "abc",
		OriginalFileName: "photo.jpg",
	})
	raw, err := json.Marshal(filter)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	assertEq := func(expr string, actual any, want any) {
		t.Helper()
		wantJSON, _ := json.Marshal(want)
		actualJSON, _ := json.Marshal(actual)
		if string(actualJSON) != string(wantJSON) {
			t.Errorf("%s = %s, want %s", expr, actualJSON, wantJSON)
		}
	}
	assertEq("filter.visibility", got["visibility"], map[string]any{"eq": "archive"})
	assertEq("filter.isFavorite", got["isFavorite"], map[string]any{"eq": true})
	assertEq("filter.hasAlbums", got["hasAlbums"], map[string]any{"eq": false})
	assertEq("filter.albumIds", got["albumIds"], map[string]any{"any": []any{"album"}})
	assertEq("filter.tagIds", got["tagIds"], map[string]any{"any": []any{"tag"}})
	assertEq("filter.personIds", got["personIds"], map[string]any{"any": []any{"person"}})
	assertEq("filter.make", got["make"], map[string]any{"eq": "Canon"})
	assertEq("filter.model", got["model"], map[string]any{"eq": "EOS"})
	assertEq("filter.country", got["country"], map[string]any{"eq": "DE"})
	assertEq("filter.state", got["state"], map[string]any{"eq": "BY"})
	assertEq("filter.city", got["city"], map[string]any{"eq": "Munich"})
	assertEq("filter.takenAt", got["takenAt"], map[string]any{"gte": "2020-01-01T00:00:00.000Z", "lte": "2020-12-31T23:59:59.999Z"})
	assertEq("filter.trashedAt", got["trashedAt"], map[string]any{"gte": "0001-01-01T00:00:00.000Z", "lte": "2021-01-01T00:00:00.000Z"})
	assertEq("filter.rating", got["rating"], map[string]any{"eq": float64(4)})
	assertEq("filter.checksum", got["checksum"], map[string]any{"eq": "abc"})
	assertEq("filter.originalFileName", got["originalFileName"], map[string]any{"like": "photo.jpg"})

	withDeleted := buildMetadataSearchFilter(&SearchMetadataQuery{WithDeleted: true})
	if _, exists := withDeleted["trashedAt"]; exists {
		t.Fatalf("withDeleted query must not constrain trashedAt: %v", withDeleted)
	}
}

func TestSearchMetadataRejectsRepeatedCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"assets":{"items":[],"nextCursor":"same","nextPage":null}}`))
	}))
	defer server.Close()

	ic := newCompatTestClient(t, server, "4.0.1")
	err := ic.callSearchMetadata(context.Background(), &SearchMetadataQuery{}, func(*Asset) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "repeated cursor") {
		t.Fatalf("error = %v, want repeated cursor error", err)
	}
}

func TestSearchMetadataKeepsLegacyPaginationForOldServers(t *testing.T) {
	for _, version := range []string{"2.6.0", "3.1.0"} {
		t.Run(version, func(t *testing.T) {
			var pages []int
			var payloads []map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode request: %v", err)
				}
				payloads = append(payloads, payload)
				pages = append(pages, int(payload["page"].(float64)))
				w.Header().Set("Content-Type", "application/json")
				if len(pages) == 1 {
					_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"a"}],"nextPage":"2","nextCursor":null}}`))
					return
				}
				_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"b"}],"nextPage":null,"nextCursor":null}}`))
			}))
			defer server.Close()

			ic := newCompatTestClient(t, server, version)
			var ids []string
			err := ic.callSearchMetadata(context.Background(), &SearchMetadataQuery{}, func(asset *Asset) error {
				ids = append(ids, asset.ID)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(ids, ",") != "a,b" {
				t.Fatalf("ids = %v, want [a b]", ids)
			}
			if len(pages) != 2 || pages[0] != 1 || pages[1] != 2 {
				t.Fatalf("pages = %v, want [1 2]", pages)
			}
			if _, exists := payloads[0]["filter"]; exists {
				t.Fatalf("legacy request must not contain filter: %v", payloads[0])
			}
			if _, exists := payloads[0]["orderBy"]; exists {
				t.Fatalf("legacy request must not contain orderBy: %v", payloads[0])
			}
		})
	}
}

func TestPrepareCallValuesByServerVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}

	legacyFields := []string{"deviceAssetId", "deviceId", "assetType", "fileExtension", "isReadOnly"}
	for _, tc := range []struct {
		version    string
		wantLegacy bool
	}{
		{version: "2.6.0", wantLegacy: true},
		{version: "3.4.3", wantLegacy: false},
		{version: "4.0.1", wantLegacy: false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			ic := &ImmichClient{DeviceUUID: "device"}
			v, err := semver.NewVersion(tc.version)
			if err != nil {
				t.Fatal(err)
			}
			ic.serverVersion = v
			values := ic.prepareCallValues(&assets.Asset{
				OriginalFileName: "photo.jpg",
				Favorite:         true,
			}, info, ".jpg", "image")
			for _, field := range legacyFields {
				_, present := values[field]
				if present != tc.wantLegacy {
					t.Errorf("field %q present = %v, want %v (%v)", field, present, tc.wantLegacy, values)
				}
			}
			for _, field := range []string{"fileCreatedAt", "fileModifiedAt", "isFavorite", "duration", "visibility"} {
				if _, present := values[field]; !present {
					t.Errorf("expected field %q in %v", field, values)
				}
			}
		})
	}
}

func TestV4ValidationErrorFormatting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Correlation-ID", "corr-1")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"Validation failed","errors":[{"code":"too_big","path":["description"],"message":"Too big: expected at most 10 characters"}]}`))
	}))
	defer server.Close()

	ic := newCompatTestClient(t, server, "4.0.1")
	err := ic.newServerCall(context.Background(), "UpdateAsset").
		do(updateRequest("/assets/id", setJSONBody(map[string]string{"description": "too long"})), responseJSON(&Asset{}))
	if err == nil {
		t.Fatal("expected validation error")
	}
	text := err.Error()
	for _, expected := range []string{"Validation failed", "description: Too big", "correlationId: corr-1"} {
		if !strings.Contains(text, expected) {
			t.Errorf("error %q does not contain %q", text, expected)
		}
	}
	if strings.Contains(text, `"code"`) {
		t.Errorf("error should be formatted instead of dumping JSON: %q", text)
	}
}

func TestLegacyAssetResponseFieldsArePreserved(t *testing.T) {
	payload := []byte(`{
		"id": "asset-id",
		"deviceAssetId": "photo.jpg-123",
		"deviceId": "legacy-device",
		"resized": true
	}`)
	var asset Asset
	if err := json.Unmarshal(payload, &asset); err != nil {
		t.Fatal(err)
	}
	if asset.DeviceAssetID != "photo.jpg-123" || asset.DeviceID != "legacy-device" || !asset.Resized {
		t.Fatalf("legacy fields not preserved: %+v", asset)
	}
}
