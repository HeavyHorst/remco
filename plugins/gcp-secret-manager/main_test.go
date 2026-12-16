package main

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"strings"
	"testing"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeClient struct {
	payloads      map[string]*pb.SecretPayload
	reads, closes int
}

func (c *fakeClient) AccessSecretVersion(_ context.Context, req *pb.AccessSecretVersionRequest, _ ...gax.CallOption) (*pb.AccessSecretVersionResponse, error) {
	c.reads++
	payload, ok := c.payloads[req.Name]
	if !ok {
		return nil, status.Error(codes.PermissionDenied, "sensitive detail")
	}
	return &pb.AccessSecretVersionResponse{Payload: payload}, nil
}

func (c *fakeClient) Close() error {
	c.closes++
	return nil
}

func TestPluginRPC(t *testing.T) {
	const name = "projects/my-project/secrets/db-password/versions/latest"
	fake := &fakeClient{payloads: map[string]*pb.SecretPayload{
		name: {Data: []byte("first\n")},
		"projects/my-project/secrets/API_key/versions/latest": {Data: []byte("second")},
	}}
	p := &plugin{newClient: func(context.Context) (secretClient, error) { return fake, nil }}
	s := rpc.NewServer()
	if err := s.RegisterName("Plugin", p); err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	go s.ServeCodec(jsonrpc.NewServerCodec(a))
	client := jsonrpc.NewClient(b)
	defer client.Close()
	var ok bool
	if err := client.Call("Plugin.Init", map[string]string{"project": "my-project"}, &ok); err != nil || !ok {
		t.Fatalf("Init: %v, %v", ok, err)
	}
	keys := []string{"/db-password", "API_key"}
	for _, want := range []string{"first\n", "rotated"} {
		var got map[string]string
		if err := client.Call("Plugin.GetValues", keys, &got); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, map[string]string{"/db-password": want, "API_key": "second"}) {
			t.Fatalf("unexpected poll result: %v", got)
		}
		fake.payloads[name].Data = []byte("rotated")
	}
	watch := map[string]any{"Prefix": "/", "Opts": map[string]any{"Keys": keys, "WaitIndex": 0}}
	if err := client.Call("Plugin.WatchPrefix", watch, new(uint64)); err == nil || !strings.Contains(err.Error(), "watch = false") {
		t.Fatalf("expected polling guidance, got %v", err)
	}
	for range 2 {
		if err := client.Call("Plugin.Close", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if fake.closes != 1 || fake.reads != 4 {
		t.Fatalf("got %d closes, %d reads", fake.closes, fake.reads)
	}
	if err := client.Call("Plugin.GetValues", keys, new(map[string]string)); err == nil {
		t.Fatal("read after close succeeded")
	}
}

func TestInitErrors(t *testing.T) {
	called := false
	p := plugin{newClient: func(context.Context) (secretClient, error) {
		called = true
		return nil, errors.New("sensitive detail")
	}}
	for _, config := range []map[string]any{nil, {"project": 42}, {"project": "bad/path"}, {"project": "my-project", "credentials": "sensitive detail"}} {
		if err := p.Init(config, new(bool)); err == nil || called || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("invalid config: %v, called=%v", err, called)
		}
	}
	if err := p.Init(map[string]any{"project": "123456"}, new(bool)); err == nil || !called || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("client error: %v, called=%v", err, called)
	}
}

func TestReadFailures(t *testing.T) {
	const prefix = "projects/my-project/secrets/"
	fake := &fakeClient{payloads: map[string]*pb.SecretPayload{
		prefix + "valid/versions/latest":   {Data: []byte("sensitive value")},
		prefix + "binary/versions/latest":  {Data: []byte{0xff}},
		prefix + "missing/versions/latest": nil,
		prefix + "corrupt/versions/latest": {Data: []byte("sensitive value"), DataCrc32C: new(int64)},
	}}
	p := plugin{client: fake, project: "my-project"}
	var got map[string]string
	for _, keys := range [][]string{nil, {"/"}, {"valid", "*"}, {"a/b"}, {"//db"}} {
		if err := p.GetValues(keys, &got); err == nil || fake.reads != 0 {
			t.Fatalf("invalid keys %v: %v, reads=%d", keys, err, fake.reads)
		}
	}
	for _, bad := range []string{"denied", "binary", "missing", "corrupt"} {
		err := p.GetValues([]string{"valid", bad}, &got)
		if err == nil || strings.Contains(err.Error(), "sensitive") || !strings.Contains(err.Error(), bad) || got != nil {
			t.Fatalf("%s: expected sanitized failure without partial values, got %v, %v", bad, got, err)
		}
	}
}
