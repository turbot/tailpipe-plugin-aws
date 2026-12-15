package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	// the machine's default principal: what the SDK's default chain finds in the environment
	defaultAccessKey = "test-default-principal-key"
	defaultSecretKey = "default-secret"
	// the identity the connection names with access_key and secret_key
	connectionAccessKey = "test-connection-key"
	connectionSecretKey = "connection-secret"
	connectionToken     = "connection-token"
	// the identity behind the connection's named profile
	profileName      = "collector"
	profileAccessKey = "test-profile-key"
	profileSecretKey = "profile-secret"
)

// isolateAwsEnv gives the test its own HOME, shared config files and AWS environment,
// with static keys in the environment standing in for the machine's default principal.
// It returns the path of the shared config file.
func isolateAwsEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	for _, k := range []string{
		"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION",
		"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3", "AWS_ENDPOINT_URL_CLOUDWATCH_LOGS",
		"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "AWS_CA_BUNDLE", "AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_MAX_ATTEMPTS",
		"AWS_USE_FIPS_ENDPOINT", "AWS_USE_DUALSTACK_ENDPOINT",
	} {
		t.Setenv(k, "") // restores the original value when the test ends
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}

	credsFile := filepath.Join(dir, "credentials")
	creds := "[default]\naws_access_key_id = " + defaultAccessKey + "\naws_secret_access_key = " + defaultSecretKey + "\n\n" +
		"[" + profileName + "]\naws_access_key_id = " + profileAccessKey + "\naws_secret_access_key = " + profileSecretKey + "\n"
	if err := os.WriteFile(credsFile, []byte(creds), 0600); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config")
	if err := os.WriteFile(configFile, []byte("[default]\n\n[profile "+profileName+"]\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", dir)
	t.Setenv("AWS_CONFIG_FILE", configFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credsFile)
	t.Setenv("AWS_ACCESS_KEY_ID", defaultAccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", defaultSecretKey)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	return configFile
}

func clientConfig(t *testing.T, c *AwsConnection) *aws.Config {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, err := c.GetClientConfiguration(ctx, nil)
	if err != nil {
		t.Fatalf("GetClientConfiguration: %v", err)
	}
	return cfg
}

func retrieveCreds(t *testing.T, cfg *aws.Config) aws.Credentials {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		t.Fatalf("retrieve credentials: %v", err)
	}
	return creds
}

func TestGetClientConfiguration_EndpointUrlKeepsStaticKeys(t *testing.T) {
	isolateAwsEnv(t)
	endpoint := "https://s3.example.internal:9000"

	cfg := clientConfig(t, &AwsConnection{
		AccessKey:    aws.String(connectionAccessKey),
		SecretKey:    aws.String(connectionSecretKey),
		SessionToken: aws.String(connectionToken),
		EndpointUrl:  aws.String(endpoint),
	})

	creds := retrieveCreds(t, cfg)
	if creds.AccessKeyID != connectionAccessKey || creds.SecretAccessKey != connectionSecretKey || creds.SessionToken != connectionToken {
		t.Errorf("credentials: got access key %q, want the connection's %q", creds.AccessKeyID, connectionAccessKey)
	}
	if got := aws.ToString(cfg.BaseEndpoint); got != endpoint {
		t.Errorf("BaseEndpoint: got %q, want %q", got, endpoint)
	}
	if cfg.HTTPClient != sharedHTTPClient {
		t.Errorf("HTTPClient: got %T, want the shared HTTP client", cfg.HTTPClient)
	}
	if cfg.Region != "us-east-1" {
		t.Errorf("Region: got %q, want the default us-east-1", cfg.Region)
	}
}

func TestGetClientConfiguration_EndpointUrlKeepsProfile(t *testing.T) {
	isolateAwsEnv(t)
	endpoint := "https://vpce-0123.s3.us-east-1.vpce.amazonaws.com"

	cfg := clientConfig(t, &AwsConnection{
		Profile:     aws.String(profileName),
		EndpointUrl: aws.String(endpoint),
	})

	if got := retrieveCreds(t, cfg).AccessKeyID; got != profileAccessKey {
		t.Errorf("credentials: got access key %q, want profile %q's %q", got, profileName, profileAccessKey)
	}
	if got := aws.ToString(cfg.BaseEndpoint); got != endpoint {
		t.Errorf("BaseEndpoint: got %q, want %q", got, endpoint)
	}
}

func TestGetClientConfiguration_EnvEndpointKeepsProfile(t *testing.T) {
	isolateAwsEnv(t)
	endpoint := "http://localhost:4566"
	t.Setenv("AWS_ENDPOINT_URL", endpoint)

	cfg := clientConfig(t, &AwsConnection{Profile: aws.String(profileName)})

	if got := retrieveCreds(t, cfg).AccessKeyID; got != profileAccessKey {
		t.Errorf("credentials: got access key %q, want profile %q's %q", got, profileName, profileAccessKey)
	}
	if got := aws.ToString(cfg.BaseEndpoint); got != endpoint {
		t.Errorf("BaseEndpoint: got %q, want %q from AWS_ENDPOINT_URL", got, endpoint)
	}
}

func TestGetClientConfiguration_EndpointUrlBeatsEnvEndpoint(t *testing.T) {
	isolateAwsEnv(t)
	t.Setenv("AWS_ENDPOINT_URL", "http://localhost:4566")
	endpoint := "https://s3.example.internal:9000"

	cfg := clientConfig(t, &AwsConnection{EndpointUrl: aws.String(endpoint)})

	if got := aws.ToString(cfg.BaseEndpoint); got != endpoint {
		t.Errorf("BaseEndpoint: got %q, want the connection's %q", got, endpoint)
	}
}

func TestGetClientConfiguration_NoEndpointUrl(t *testing.T) {
	isolateAwsEnv(t)

	cfg := clientConfig(t, &AwsConnection{
		AccessKey: aws.String(connectionAccessKey),
		SecretKey: aws.String(connectionSecretKey),
	})

	if cfg.BaseEndpoint != nil {
		t.Errorf("BaseEndpoint: got %q, want none", aws.ToString(cfg.BaseEndpoint))
	}
	if got := retrieveCreds(t, cfg).AccessKeyID; got != connectionAccessKey {
		t.Errorf("credentials: got access key %q, want the connection's %q", got, connectionAccessKey)
	}
}

// A connection that names its own identity and an endpoint (a VPC endpoint or an
// S3-compatible store) must send that endpoint requests signed by that identity, never
// by the machine's default principal.
func TestGetClientConfiguration_EndpointRequestsSignedByConnectionIdentity(t *testing.T) {
	tests := []struct {
		name    string
		conn    func(endpoint string) *AwsConnection
		wantKey string
	}{
		{
			name: "static keys",
			conn: func(endpoint string) *AwsConnection {
				return &AwsConnection{
					AccessKey:   aws.String(connectionAccessKey),
					SecretKey:   aws.String(connectionSecretKey),
					EndpointUrl: aws.String(endpoint),
				}
			},
			wantKey: connectionAccessKey,
		},
		{
			name: "profile",
			conn: func(endpoint string) *AwsConnection {
				return &AwsConnection{Profile: aws.String(profileName), EndpointUrl: aws.String(endpoint)}
			},
			wantKey: profileAccessKey,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateAwsEnv(t)

			var mu sync.Mutex
			var auths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				auths = append(auths, r.Header.Get("Authorization"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Buckets></Buckets></ListAllMyBucketsResult>`))
			}))
			defer srv.Close()

			cfg := clientConfig(t, tt.conn(srv.URL))
			client := s3.NewFromConfig(*cfg, func(o *s3.Options) { o.UsePathStyle = true })

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := client.ListBuckets(ctx, &s3.ListBucketsInput{}); err != nil {
				t.Fatalf("ListBuckets against the endpoint: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(auths) == 0 {
				t.Fatal("the endpoint got no request")
			}
			for _, auth := range auths {
				if !strings.Contains(auth, "Credential="+tt.wantKey+"/") {
					t.Errorf("request signed as %q, want access key %q", auth, tt.wantKey)
				}
				if strings.Contains(auth, defaultAccessKey) {
					t.Errorf("request signed by the default principal %q", defaultAccessKey)
				}
			}
		})
	}
}

// endpointServer stands in for an S3 endpoint and counts the requests it gets.
type endpointServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits int
}

func newEndpointServer(t *testing.T) *endpointServer {
	t.Helper()
	e := &endpointServer{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.hits++
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Buckets></Buckets></ListAllMyBucketsResult>`))
	}))
	t.Cleanup(e.Close)
	return e
}

func (e *endpointServer) requests() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits
}

func listBuckets(t *testing.T, cfg *aws.Config) {
	t.Helper()
	client := s3.NewFromConfig(*cfg, func(o *s3.Options) { o.UsePathStyle = true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := client.ListBuckets(ctx, &s3.ListBucketsInput{}); err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
}

// The connection's endpoint goes to every service, ahead of a service-specific endpoint
// set in the environment or in the profile's services section, as before the fix.
func TestGetClientConfiguration_EndpointUrlBeatsServiceEndpoint(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, configFile, otherURL string)
	}{
		{
			name: "AWS_ENDPOINT_URL_S3",
			setup: func(t *testing.T, _, otherURL string) {
				t.Setenv("AWS_ENDPOINT_URL_S3", otherURL)
			},
		},
		{
			name: "profile services section",
			setup: func(t *testing.T, configFile, otherURL string) {
				cfg := "[profile " + profileName + "]\nservices = other\n\n[services other]\ns3 =\n  endpoint_url = " + otherURL + "\n"
				if err := os.WriteFile(configFile, []byte(cfg), 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configFile := isolateAwsEnv(t)
			conn, other := newEndpointServer(t), newEndpointServer(t)
			tt.setup(t, configFile, other.URL)

			listBuckets(t, clientConfig(t, &AwsConnection{Profile: aws.String(profileName), EndpointUrl: aws.String(conn.URL)}))

			if conn.requests() == 0 || other.requests() != 0 {
				t.Errorf("requests: connection's endpoint got %d, the service-specific one got %d; want all on the connection's", conn.requests(), other.requests())
			}
		})
	}
}

// Without an endpoint on the connection, the SDK's own service-specific endpoint still applies.
func TestGetClientConfiguration_NoEndpointUrlKeepsServiceEndpoint(t *testing.T) {
	isolateAwsEnv(t)
	other := newEndpointServer(t)
	t.Setenv("AWS_ENDPOINT_URL_S3", other.URL)

	listBuckets(t, clientConfig(t, &AwsConnection{Profile: aws.String(profileName)}))

	if other.requests() == 0 {
		t.Error("AWS_ENDPOINT_URL_S3 got no request; want the SDK to use it when the connection sets no endpoint")
	}
}
