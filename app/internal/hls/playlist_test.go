package hls

import (
	"net/url"
	"testing"
)

func TestParseMediaPlaylist(t *testing.T) {
	base, _ := url.Parse("https://cdn.example.com/live/index.m3u8")
	content := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:10
#EXT-X-MEDIA-SEQUENCE:5
#EXTINF:9.0,
seg005.ts
#EXTINF:9.0,
https://cdn.example.com/live/seg006.ts
#EXT-X-ENDLIST
`
	pl, err := ParsePlaylist(content, base)
	if err != nil {
		t.Fatal(err)
	}
	if pl.IsMaster {
		t.Fatal("expected media playlist")
	}
	if len(pl.Segments) != 2 {
		t.Fatalf("segments=%d", len(pl.Segments))
	}
	if pl.Segments[0].URI != "https://cdn.example.com/live/seg005.ts" {
		t.Fatalf("uri0=%s", pl.Segments[0].URI)
	}
	if pl.Segments[0].Seq != 5 {
		t.Fatalf("seq=%d", pl.Segments[0].Seq)
	}
	if !pl.HasEndList {
		t.Fatal("expected endlist")
	}
}

func TestParseMasterPlaylist(t *testing.T) {
	base, _ := url.Parse("https://cdn.example.com/master.m3u8")
	content := `#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360
low.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2800000,RESOLUTION=1280x720
high.m3u8
`
	pl, err := ParsePlaylist(content, base)
	if err != nil {
		t.Fatal(err)
	}
	if !pl.IsMaster {
		t.Fatal("expected master")
	}
	best := pl.BestVariant()
	if best == nil || best.Bandwidth != 2800000 {
		t.Fatalf("best=%v", best)
	}
}
