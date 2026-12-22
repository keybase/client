package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/kbhttp/manager"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/stretchr/testify/require"
)

// The app matches the string the page posts against the results' TargetUrl, so each result has to
// carry its TargetUrl, escaped for the attribute it sits in.
func TestChatSrvGiphyGalleryPostsSelectionToApp(t *testing.T) {
	tc := externalstest.SetupTest(t, "giphygallery", 0)
	defer tc.Cleanup()

	g := globals.NewContext(tc.G, &globals.ChatContext{})
	srv := NewAttachmentHTTPSrv(g, manager.NewSrv(tc.G), types.DummyAttachmentFetcher{},
		func() chat1.RemoteInterface { return nil })

	galleryURL := srv.GetGiphyGalleryURL(context.TODO(), []chat1.GiphySearchResult{
		{TargetUrl: "https://keybase.io/a.gif?x=1&y=2", PreviewUrl: "http://127.0.0.1/at?key=gf1"},
		{TargetUrl: `https://keybase.io/"><script>`, PreviewUrl: "http://127.0.0.1/at?key=gf2"},
	})
	require.NotEmpty(t, galleryURL)

	w := httptest.NewRecorder()
	srv.serveGiphyGallery(context.TODO(), w, httptest.NewRequest(http.MethodGet, galleryURL, nil))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	require.Contains(t, body, "window.ReactNativeWebView.postMessage(targetURL)")
	require.Contains(t, body, `src="http://127.0.0.1/at?key=gf1" data-target="https://keybase.io/a.gif?x=1&amp;y=2"`)
	require.Contains(t, body, `data-target="https://keybase.io/&#34;&gt;&lt;script&gt;"`)
}
