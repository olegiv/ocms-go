# Video Embedding

oCMS supports embedding videos on pages as an optional field, rendered between the page header and body content.

## Supported Providers

| Provider | Status | URL Formats |
|----------|--------|-------------|
| YouTube  | Supported | `youtube.com/watch?v=ID`, `youtu.be/ID`, `youtube.com/embed/ID`, `youtube.com/shorts/ID`, `m.youtube.com/watch?v=ID` |
| Vimeo    | Planned | - |

## How It Works

1. In the admin page editor, expand the **Video** section and paste a video URL
2. Optionally add a **Video Title** (max 255 bytes in the admin editor) displayed above the embed
3. The admin editor validates the URL server-side against registered providers
4. The frontend renders a local video placeholder between the page header and body content.
5. The Default and Developer core themes and the Starter theme (`custom/themes/starter/`) include responsive video styling (16:9 aspect ratio), each with its own class names

## Consent and playback

With the Privacy module enabled, a video page adds an optional **External media → YouTube** switch to Klaro. Opening the local placeholder shows settings. Visitors must save permission before a player can load. Google Analytics permission alone has no effect on videos. A returning visitor who previously accepted only Analytics may see the notice again when first visiting a video page.

The initial HTML contains a validated video ID and a direct link. With JavaScript or the Privacy module disabled, only the link is available. The site fetches no remote preview. After consent, the browser contacts YouTube and the player may use browser storage. Withdrawing permission removes the frames. Third-party storage remains under the provider’s control.

## Security

- **Server-side URL parsing**: Video URLs are parsed on the server to extract video IDs. Raw URLs are never placed directly into iframes.
- **Player origin**: Only consented players use `youtube-nocookie.com`. The domain alone does not prevent telemetry.
- **Strict video ID validation**: YouTube video IDs are validated against a strict 11-character alphanumeric pattern (`[a-zA-Z0-9_-]{11}`).
- **CSP configuration**: The Content Security Policy `frame-src` directive includes `https://www.youtube-nocookie.com` to allow video iframes.
- **XSS prevention**: Malicious video IDs (containing HTML/JS) are rejected by the ID pattern validator.

## REST API

The `video_url` and `video_title` fields are available in the pages API:

```bash
# Create page with video and title
curl -X POST /api/v2/pages \
  -H "Authorization: Bearer API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"title": "My Video Post", "slug": "video-post", "body": "...", "status": "draft", "video_url": "https://www.youtube.com/watch?v=dQw4w9WgXcQ", "video_title": "Introduction Video"}'

# Update page video
curl -X PUT /api/v2/pages/1 \
  -H "Authorization: Bearer API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"video_url": "https://youtu.be/dQw4w9WgXcQ", "video_title": "Updated Title"}'

# Remove video (set to empty string)
curl -X PUT /api/v2/pages/1 \
  -H "Authorization: Bearer API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"video_url": ""}'
```

The REST API checks only the URL scheme (`http`, `https` or none) and a 2048-character limit on `video_url`. It does not check that a provider recognizes the URL, and `video_title` has no length limit. A URL that no provider recognizes is stored but renders no embed. The provider check and the 255-character title limit apply only to the admin editor.

## Import/Export

The `video_url` and `video_title` fields are included in page exports and can be imported from JSON/ZIP files.

## Theme Integration

Every bundled theme renders the video embed with an optional title. The markup below is the Default theme's; the Developer theme uses `dev-page-video` and `dev-page-video-title`, and the Starter theme uses `st-article__video` and `st-article__video-title`:

```html
{{if .Page.VideoEmbedHTML}}
<div class="page-video">
    {{if .Page.VideoTitle}}<h3 class="page-video-title">{{.Page.VideoTitle}}</h3>{{end}}
    {{.Page.VideoEmbedHTML}}
</div>
{{end}}
```

Custom themes should render `{{privacyHead .CSPNonce}}` in the head, include the privacy settings link and use a positioned video container. The bundled consent helper runs before Klaro. Use `make assets` when building core. Never add a remote poster, CSS background, preload or ready-to-load iframe to the placeholder.

For a responsive container, use the following CSS.

```css
.page-video {
    position: relative;
    width: 100%;
    padding-bottom: 56.25%; /* 16:9 aspect ratio */
    margin-bottom: 2rem;
    overflow: hidden;
}
.page-video iframe {
    position: absolute;
    top: 0;
    left: 0;
    width: 100%;
    height: 100%;
    border: 0;
}
```

## Adding New Providers

The video system is designed for extensibility. To add a new provider:

1. Create a new struct implementing `video.Provider` in `internal/video/video.go`
2. Add URL matching, ID extraction, and embed HTML generation
3. Register it in `NewRegistry()`
4. Add the provider's embed domain to CSP `frame-src` in `internal/middleware/security.go`
5. Update the validation hint text in translations
