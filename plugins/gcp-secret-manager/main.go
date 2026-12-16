package main

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"log/slog"
	"net/rpc/jsonrpc"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/googleapis/gax-go/v2"
	"github.com/natefinch/pie"
	"google.golang.org/api/option"
	"google.golang.org/grpc/status"
)

type secretClient interface {
	AccessSecretVersion(context.Context, *pb.AccessSecretVersionRequest, ...gax.CallOption) (*pb.AccessSecretVersionResponse, error)
	Close() error
}

type plugin struct {
	mu        sync.Mutex
	newClient func(context.Context) (secretClient, error)
	client    secretClient
	project   string
}

func main() {
	p := &plugin{newClient: func(ctx context.Context) (secretClient, error) {
		// SDK debug logs can contain response payloads.
		return secretmanager.NewClient(ctx, option.WithLogger(slog.New(slog.DiscardHandler)))
	}}
	defer p.Close(nil, nil)
	server := pie.NewProvider()
	if err := server.RegisterName("Plugin", p); err != nil {
		log.Fatal(err)
	}
	server.ServeCodec(jsonrpc.NewServerCodec)
}

var (
	projectID = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]+)$`)
	secretID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
)

func (p *plugin) Init(config map[string]any, ok *bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		return errors.New("plugin already initialized")
	}
	project, _ := config["project"].(string)
	if len(config) != 1 || !projectID.MatchString(project) {
		return errors.New("config requires only project (Google Cloud project ID or number as a string)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := p.newClient(ctx)
	if err != nil {
		return errors.New("cannot initialize Secret Manager client; check Application Default Credentials")
	}
	p.client, p.project = client, project
	*ok = true
	return nil
}

func (p *plugin) GetValues(keys []string, reply *map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client == nil {
		return errors.New("plugin not initialized")
	}
	if len(keys) == 0 {
		return errors.New("configure at least one secret ID in keys")
	}
	for _, key := range keys {
		if !secretID.MatchString(strings.TrimPrefix(key, "/")) {
			return errors.New("keys must be individual secret IDs, optionally starting with /")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		name := fmt.Sprintf("projects/%s/secrets/%s/versions/latest", p.project, strings.TrimPrefix(key, "/"))
		res, err := p.client.AccessSecretVersion(ctx, &pb.AccessSecretVersionRequest{Name: name})
		if err != nil {
			// Remco logs RPC errors. Never forward raw SDK or authentication errors.
			return fmt.Errorf("access secret %q: %s", key, status.Code(err))
		}
		payload := res.GetPayload()
		if payload == nil || !utf8.Valid(payload.Data) {
			return fmt.Errorf("missing or non-UTF-8 payload for %q", key)
		}
		if sum := payload.DataCrc32C; sum != nil && int64(crc32.Checksum(payload.Data, crc32.MakeTable(crc32.Castagnoli))) != *sum {
			return fmt.Errorf("checksum mismatch for %q", key)
		}
		values[key] = string(payload.Data)
	}
	*reply = values
	return nil
}

func (*plugin) WatchPrefix(_ map[string]any, _ *uint64) error {
	return errors.New("Secret Manager requires polling: set watch = false and interval > 0")
}

// JSON-RPC requires a non-null result even though Remco discards it.
func (p *plugin) Close(_ any, _ *bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client == nil {
		return nil
	}
	err := p.client.Close()
	p.client = nil
	if err != nil {
		return errors.New("cannot close Secret Manager client")
	}
	return nil
}
