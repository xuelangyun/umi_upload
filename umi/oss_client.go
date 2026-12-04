package umi

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
)

type RemoteObj struct {
	Name string
	Size int64
}

type NetWaitCallback func(ev string, waited float64, errText string)

// OSSClient abstracts OSS bucket operations so production uses Alibaba Cloud OSS Go SDK v2
// and smoke tests can also exercise either mock HTTP servers or fake OSS implementations.
type OSSClient interface {
	BucketName() string
	KeyOf(uri string) (string, error)
	PutObject(uri string, data []byte) error
	ReadObject(uri string) ([]byte, bool, error)
	ListObjects(uriPrefix string) ([]RemoteObj, error)
	UploadFile(localPath, key string, size int64, ckptDir string, onProgress, onTraffic func(int64)) error
	TestBucket() error
	SetNetCallback(cb NetWaitCallback)
}

type OSSParams struct {
	StorageType    string // "aliyun" (default) or "s3", selected explicitly by the saved profile
	Endpoint       string
	AK             string
	SK             string
	Bucket         string
	Jobs           int
	Parallel       int
	NetWaitMinutes float64 // 0 = no wait, >0 = max minutes to wait & auto-recover on network outage
}

// ProbeMin and ProbeMax control network recovery polling intervals in seconds (configurable for fast tests).
var (
	ProbeMin = 5.0
	ProbeMax = 60.0
)

// NewOSSClientFunc selects the protocol by endpoint, matching sample/upload_umi_sdk.py:
// Alibaba Cloud OSS uses the Alibaba OSS SDK; MinIO/S3-compatible endpoints use AWS Signature V4.
var NewOSSClientFunc = func(p OSSParams) (OSSClient, error) {
	// Never infer the storage protocol from the hostname. Alibaba OSS is the safe default,
	// including when it is accessed through a custom CNAME or proxy endpoint.
	if strings.EqualFold(strings.TrimSpace(p.StorageType), "s3") {
		return NewS3CompatibleClient(p)
	}
	return NewAliyunOSSClient(p)
}

func BuildOSSParams(cfg map[string]string, bucket string) OSSParams {
	if cfg == nil {
		cfg = ActiveCfg()
	}
	jobs, _ := strconv.Atoi(cfg["jobs"])
	if jobs <= 0 {
		jobs = 3
	}
	parallel, _ := strconv.Atoi(cfg["parallel"])
	if parallel <= 0 {
		parallel = 4
	}
	netWait := 30.0
	if raw, ok := cfg["net_wait"]; ok && strings.TrimSpace(raw) != "" {
		if v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && v >= 0 {
			netWait = v
		}
	}
	storageType := strings.ToLower(strings.TrimSpace(cfg["storage_type"]))
	if storageType == "" {
		storageType = "aliyun"
	}
	return OSSParams{
		StorageType:    storageType,
		Endpoint:       strings.TrimSpace(cfg["endpoint"]),
		AK:             strings.TrimSpace(cfg["ak"]),
		SK:             strings.TrimSpace(cfg["sk"]),
		Bucket:         strings.TrimSpace(bucket),
		Jobs:           jobs,
		Parallel:       parallel,
		NetWaitMinutes: netWait,
	}
}

var (
	reAliyunRegion1 = regexp.MustCompile(`(?i)(?:^|\.)oss-([a-z0-9-]+?)(?:-internal|-accelerate|-overseas)?\.aliyuncs\.com$`)
	reAliyunRegion2 = regexp.MustCompile(`(?i)^([a-z0-9-]+?)\.oss(?:-internal)?\.aliyuncs\.com$`)
)

func parseEndpointInfo(rawEndpoint string) (normalizedEndpoint, region string, isAliyun, usePathStyle bool) {
	ep := strings.TrimSpace(rawEndpoint)
	if ep == "" {
		ep = SDKDefaults["endpoint"]
	}
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return ep, "cn-hangzhou", false, false
	}
	host := strings.ToLower(u.Hostname())
	if m := reAliyunRegion1.FindStringSubmatch(host); m != nil {
		return ep, m[1], true, false
	}
	if m := reAliyunRegion2.FindStringSubmatch(host); m != nil {
		return ep, m[1], true, false
	}
	// Custom / MinIO / IP / localhost endpoints are S3-compatible and must use AWS Signature V4.
	return ep, "us-east-1", false, true
}

var (
	sharedUploadTransportOnce sync.Once
	sharedUploadTransportInst *http.Transport
)

// sharedAliyunUploadTransport 返回所有阿里云 OSS 客户端共用的 HTTP 长连接传输池。
// 禁用 ForceAttemptHTTP2 以利用多路 HTTP/1.1 Keep-Alive 避免单 TCP 队头阻塞，并放宽响应超时以适应大分片。
func sharedAliyunUploadTransport() *http.Transport {
	sharedUploadTransportOnce.Do(func() {
		sharedUploadTransportInst = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   8 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          256,
			MaxIdleConnsPerHost:   128,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: 180 * time.Second,
			WriteBufferSize:       64 * 1024,
			ReadBufferSize:        32 * 1024,
			DisableCompression:    true,
		}
	})
	return sharedUploadTransportInst
}

// AliyunOSSClient implements OSSClient on top of github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss.
type AliyunOSSClient struct {
	params     OSSParams
	client     *oss.Client
	probeCli   *oss.Client
	netCB      NetWaitCallback
	waitedMu   sync.Mutex
	waitedUsed float64
}

func NewAliyunOSSClient(p OSSParams) (*AliyunOSSClient, error) {
	if p.AK == "" || p.SK == "" {
		return nil, NewUploadError("请先在右上角「配置」填写并保存 Access Key ID 和 Secret")
	}
	if p.Bucket == "" {
		return nil, NewUploadError("Bucket 不能为空")
	}
	ep, region, isAliyun, pathStyle := parseEndpointInfo(p.Endpoint)
	cred := credentials.NewStaticCredentialsProvider(p.AK, p.SK)

	buildCfg := func(maxAttempts int, readWriteTimeout time.Duration, httpClient *http.Client) *oss.Config {
		cfg := oss.LoadDefaultConfig().
			WithCredentialsProvider(cred).
			WithEndpoint(ep).
			WithRegion(region).
			WithUsePathStyle(pathStyle).
			WithRetryMaxAttempts(maxAttempts).
			WithConnectTimeout(8 * time.Second).
			WithReadWriteTimeout(readWriteTimeout)
		if httpClient != nil {
			cfg = cfg.WithHttpClient(httpClient)
		}
		if !isAliyun {
			// Retained for direct mock-client tests. Production endpoint selection
			// routes custom endpoints through NewS3CompatibleClient instead.
			cfg = cfg.WithSignatureVersion(oss.SignatureVersionV1)
		}
		return cfg
	}

	// 主客户端复用共享 Keep-Alive 连接池，单片重试 3 次（共 4 次尝试）并采用 180s 读写超时
	mainHttpClient := &http.Client{Transport: sharedAliyunUploadTransport()}
	mainCli := oss.NewClient(buildCfg(4, 180*time.Second, mainHttpClient))
	probeCli := oss.NewClient(buildCfg(1, 8*time.Second, nil))

	return &AliyunOSSClient{
		params:   p,
		client:   mainCli,
		probeCli: probeCli,
	}, nil
}

func (c *AliyunOSSClient) BucketName() string { return c.params.Bucket }

func (c *AliyunOSSClient) SetNetCallback(cb NetWaitCallback) { c.netCB = cb }

func (c *AliyunOSSClient) KeyOf(uri string) (string, error) {
	pre := "oss://" + c.params.Bucket + "/"
	if !strings.HasPrefix(uri, pre) {
		return "", NewUploadError("不是 %s 桶里的路径: %s", c.params.Bucket, uri)
	}
	return uri[len(pre):], nil
}

func (c *AliyunOSSClient) TestBucket() error {
	ctx, cancel := context.WithTimeout(AppCtx, 8*time.Second)
	defer cancel()
	_, err := c.probeCli.ListObjectsV2(ctx, &oss.ListObjectsV2Request{
		Bucket:  oss.Ptr(c.params.Bucket),
		MaxKeys: 1,
	})
	return err
}

func isNoSuchKey(err error) bool {
	if err == nil {
		return false
	}
	var svcErr *oss.ServiceError
	if errors.As(err, &svcErr) {
		if svcErr.StatusCode == http.StatusNotFound || svcErr.Code == "NoSuchKey" {
			return true
		}
	}
	var s3Err *S3APIError
	if errors.As(err, &s3Err) && (s3Err.StatusCode == http.StatusNotFound || s3Err.Code == "NoSuchKey") {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "NoSuchKey") || strings.Contains(msg, "StatusCode: 404") || strings.Contains(msg, "status code 404")
}

// isNoSuchUpload 判断错误是否为分片 UploadId 失效或已清理。
func isNoSuchUpload(err error) bool {
	if err == nil {
		return false
	}
	var svcErr *oss.ServiceError
	if errors.As(err, &svcErr) && svcErr.Code == "NoSuchUpload" {
		return true
	}
	return strings.Contains(err.Error(), "NoSuchUpload")
}

// clearOSSUploadCheckpoints 清理指定本地文件失效的分片上传断点文件（.ucp），以便重试时重新初始化上传。
func clearOSSUploadCheckpoints(localPath, ckptDir string) {
	if ckptDir == "" {
		return
	}
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		absPath = localPath
	}
	srcHash := md5.Sum([]byte(absPath))
	prefix := hex.EncodeToString(srcHash[:]) + "-"
	dirs := []string{ckptDir}
	if parent := filepath.Dir(ckptDir); parent != ckptDir {
		dirs = append(dirs, parent)
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, oss.CheckpointFileSuffixUploader) {
				_ = os.Remove(filepath.Join(dir, name))
			}
		}
	}
}

// LooksNetwork detects transient network/socket/DNS/5xx errors eligible for disconnect wait-and-resume.
func LooksNetwork(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) && AppCtx.Err() != nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var svcErr *oss.ServiceError
	if errors.As(err, &svcErr) {
		return svcErr.StatusCode == 408 || svcErr.StatusCode == 429 || svcErr.StatusCode >= 500
	}
	var s3Err *S3APIError
	if errors.As(err, &s3Err) {
		return s3Err.StatusCode == 408 || s3Err.StatusCode == 429 || s3Err.StatusCode >= 500
	}
	s := strings.ToLower(err.Error())
	for _, kw := range []string{
		"timeout", "timed out", "connection reset", "connection refused",
		"connection aborted", "broken pipe", "eof", "no such host",
		"temporary failure", "network is unreachable", "no route to host",
		"tls handshake", "server closed idle connection", "dial tcp",
		"read tcp", "write tcp", "http2: client connection lost",
		"serviceunavailable", "internalerror", "requesttimeout",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func (c *AliyunOSSClient) waitNetworkIfAllowed(cause error) error {
	budgetSec := c.params.NetWaitMinutes * 60.0
	if budgetSec <= 0 || !LooksNetwork(cause) {
		return cause
	}
	c.waitedMu.Lock()
	rem := budgetSec - c.waitedUsed
	c.waitedMu.Unlock()
	if rem <= 0 {
		return NewUploadError("网络中断超过 %g 分钟仍未恢复，已保留断点，网络恢复后重新上传即可续传: %v", c.params.NetWaitMinutes, cause)
	}

	t0 := time.Now()
	if c.netCB != nil {
		c.netCB("down", 0, cause.Error())
	}
	sleepSec := ProbeMin
	for {
		waited := time.Since(t0).Seconds()
		if waited >= rem {
			if c.netCB != nil {
				c.netCB("giveup", waited, cause.Error())
			}
			return NewUploadError("网络中断超过 %g 分钟仍未恢复，已保留断点，网络恢复后重新上传即可续传: %v", c.params.NetWaitMinutes, cause)
		}
		waitDur := math.Min(sleepSec, rem-waited)
		if waitDur > 0 {
			select {
			case <-AppCtx.Done():
				return AppCtx.Err()
			case <-time.After(time.Duration(waitDur * float64(time.Second))):
			}
		}
		waited = time.Since(t0).Seconds()
		if c.netCB != nil {
			c.netCB("tick", waited, "")
		}
		if probeErr := c.TestBucket(); probeErr == nil {
			c.waitedMu.Lock()
			c.waitedUsed += waited
			c.waitedMu.Unlock()
			if c.netCB != nil {
				c.netCB("up", waited, "")
			}
			return nil
		}
		sleepSec = math.Min(sleepSec*1.5, ProbeMax)
	}
}

func (c *AliyunOSSClient) runWithRetry(op func() error) error {
	tries := 0
	nets := 0
	budgetSec := c.params.NetWaitMinutes * 60.0
	for {
		if AppCtx.Err() != nil {
			return AppCtx.Err()
		}
		err := op()
		if err == nil {
			return nil
		}
		if isNoSuchKey(err) {
			return err
		}
		if budgetSec > 0 && LooksNetwork(err) && nets < 60 {
			nets++
			if werr := c.waitNetworkIfAllowed(err); werr != nil {
				return werr
			}
			continue
		}
		tries++
		if tries >= 3 {
			return err
		}
		backoff := time.Duration(tries) * 300 * time.Millisecond
		select {
		case <-AppCtx.Done():
			return AppCtx.Err()
		case <-time.After(backoff):
		}
	}
}

func (c *AliyunOSSClient) PutObject(uri string, data []byte) error {
	key, err := c.KeyOf(uri)
	if err != nil {
		return err
	}
	return c.runWithRetry(func() error {
		_, err := c.client.PutObject(AppCtx, &oss.PutObjectRequest{
			Bucket: oss.Ptr(c.params.Bucket),
			Key:    oss.Ptr(key),
			Body:   bytes.NewReader(data),
		})
		return err
	})
}

func (c *AliyunOSSClient) ReadObject(uri string) ([]byte, bool, error) {
	key, err := c.KeyOf(uri)
	if err != nil {
		return nil, false, err
	}
	var out []byte
	var found bool
	err = c.runWithRetry(func() error {
		res, gerr := c.client.GetObject(AppCtx, &oss.GetObjectRequest{
			Bucket: oss.Ptr(c.params.Bucket),
			Key:    oss.Ptr(key),
		})
		if gerr != nil {
			if isNoSuchKey(gerr) {
				found = false
				out = nil
				return nil
			}
			return gerr
		}
		defer res.Body.Close()
		b, rerr := io.ReadAll(res.Body)
		if rerr != nil {
			return rerr
		}
		out = b
		found = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, found, nil
}

func (c *AliyunOSSClient) ListObjects(uriPrefix string) ([]RemoteObj, error) {
	prefix, err := c.KeyOf(uriPrefix)
	if err != nil {
		return nil, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	var result []RemoteObj
	err = c.runWithRetry(func() error {
		result = nil
		var token *string
		for {
			res, lerr := c.client.ListObjectsV2(AppCtx, &oss.ListObjectsV2Request{
				Bucket:            oss.Ptr(c.params.Bucket),
				Prefix:            oss.Ptr(prefix),
				MaxKeys:           1000,
				ContinuationToken: token,
			})
			if lerr != nil {
				return lerr
			}
			for _, obj := range res.Contents {
				k := oss.ToString(obj.Key)
				if !strings.HasPrefix(k, prefix) {
					continue
				}
				rel := k[len(prefix):]
				if rel == "" || strings.HasSuffix(rel, "/") {
					continue
				}
				result = append(result, RemoteObj{
					Name: rel,
					Size: obj.Size,
				})
			}
			if !res.IsTruncated || res.NextContinuationToken == nil || *res.NextContinuationToken == "" {
				break
			}
			token = res.NextContinuationToken
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type ossUploadCheckpointData struct {
	FilePath string
	FileMeta struct {
		Size         int64
		LastModified string
	}
	ObjectInfo struct {
		Name string
	}
	PartSize int64
	UploadInfo struct {
		UploadId string
	}
}

type ossUploadCheckpoint struct {
	Magic string
	MD5   string
	Data  ossUploadCheckpointData
}

const (
	adaptiveMinPartSize      int64 = 4 * 1024 * 1024
	adaptiveMaxIdealPartSize int64 = 64 * 1024 * 1024
	adaptiveHardMaxPartSize  int64 = 5 * 1024 * 1024 * 1024
	adaptiveMaxPartNumInner  int64 = 1000
	adaptiveMaxIdealPartNum  int64 = 500
	adaptiveAlignBytes       int64 = 1024 * 1024
	adaptiveMaxParallel            = 12
)

// UploadPartPlan 描述单个文件本次上传使用的自适应分片尺寸、分片总数与分片并发数。
type UploadPartPlan struct {
	PartSize  int64
	PartCount int
	Parallel  int
}

// CalcAdaptivePartSize 参照 oss-browser2 算法按文件大小动态计算分片大小，兼顾连接吞吐与分片数量。
func CalcAdaptivePartSize(fileSize int64) int64 {
	if fileSize <= MultipartThreshold {
		return PartSize
	}
	ceilDiv := func(a, b int64) int64 {
		return (a + b - 1) / b
	}
	partSize := ceilDiv(fileSize, adaptiveMaxPartNumInner)
	if partSize < adaptiveMinPartSize {
		partSize = adaptiveMinPartSize
	}
	if partSize > adaptiveHardMaxPartSize {
		partSize = adaptiveHardMaxPartSize
	}
	partCount := ceilDiv(fileSize, partSize)
	for partCount > adaptiveMaxIdealPartNum && partSize < adaptiveMaxIdealPartSize {
		partCount = max(1, partCount/5)
		partSize = ceilDiv(fileSize, partCount)
	}
	partSize = ceilDiv(partSize, adaptiveAlignBytes) * adaptiveAlignBytes
	if partSize > adaptiveMaxIdealPartSize {
		partSize = adaptiveMaxIdealPartSize
	}
	if partSize > fileSize {
		partSize = fileSize
	}
	// 超大文件若触发 OSS 单对象 10000 分片硬上限，则按步长放大分片尺寸
	for ceilDiv(fileSize, partSize) >= int64(oss.MaxUploadParts) && partSize < adaptiveHardMaxPartSize {
		partSize += adaptiveMinPartSize
	}
	if partSize > adaptiveHardMaxPartSize {
		partSize = adaptiveHardMaxPartSize
	}
	return partSize
}

// CalcAdaptiveParallel 严格按 oss-browser2 阶梯策略依据分片数确定单文件分片并发度。
func CalcAdaptiveParallel(fileSize, partSize int64, parallelLimit int) int {
	if fileSize <= MultipartThreshold || partSize <= 0 {
		return 1
	}
	partCount := int((fileSize + partSize - 1) / partSize)
	if partCount <= 1 {
		return 1
	}
	var parallel int
	switch {
	case partCount < 2:
		parallel = 1
	case partCount < 4:
		parallel = 2
	case partCount <= 20:
		parallel = 4
	case partCount <= 300:
		parallel = 8
	case partCount <= 500:
		parallel = 10
	default:
		parallel = adaptiveMaxParallel
	}
	if parallelLimit > 0 && parallel > parallelLimit {
		parallel = parallelLimit
	}
	if parallel > partCount {
		parallel = partCount
	}
	if parallel < 1 {
		parallel = 1
	}
	return parallel
}

// EffectiveAdaptiveParallel 返回当前运行时生效的分片并发基准值。
// 动态调优只影响后续开始的文件，不改变正在上传的文件。
func EffectiveAdaptiveParallel() int {
	return CurrentUploadParallel(4)
}

// BuildUploadPartPlan 根据文件大小与并发上限生成完整分片执行计划（小于阈值时为直传）。
func BuildUploadPartPlan(fileSize int64, parallelLimit int) UploadPartPlan {
	if parallelLimit <= 0 {
		parallelLimit = adaptiveMaxParallel
	}
	if fileSize <= 0 {
		return UploadPartPlan{PartSize: 0, PartCount: 1, Parallel: 1}
	}
	if fileSize <= MultipartThreshold {
		return UploadPartPlan{PartSize: fileSize, PartCount: 1, Parallel: 1}
	}
	partSize := CalcAdaptivePartSize(fileSize)
	partCount := int((fileSize + partSize - 1) / partSize)
	if partCount < 1 {
		partCount = 1
	}
	return UploadPartPlan{
		PartSize:  partSize,
		PartCount: partCount,
		Parallel:  CalcAdaptiveParallel(fileSize, partSize, parallelLimit),
	}
}

func isOSSResumeProgress(resumeBytes, inc, transferred int64) bool {
	return resumeBytes > 0 && inc == resumeBytes && transferred == resumeBytes
}

func consecutiveOSSPartOffset(nextPart int32, parts []oss.Part, partSize int64) (int32, bool) {
	for _, part := range parts {
		if part.PartNumber != nextPart || part.Size != partSize {
			return nextPart, false
		}
		nextPart++
	}
	return nextPart, true
}

// checkpointResumeBytes mirrors the OSS SDK v1.6.1 checkpoint validation and
// consecutive-full-part calculation. The SDK reports resumed bytes through
// ProgressFn even though those bytes were transferred in an earlier attempt.
func (c *AliyunOSSClient) checkpointResumeBytes(localPath, key, ckptDir string) int64 {
	if ckptDir == "" {
		return 0
	}
	info, err := os.Stat(localPath)
	if err != nil {
		return 0
	}
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		return 0
	}
	srcHash := md5.Sum([]byte(absPath))
	prefix := hex.EncodeToString(srcHash[:]) + "-"
	checkpointDir := filepath.Dir(ckptDir)
	entries, err := os.ReadDir(checkpointDir)
	if err != nil {
		return 0
	}

	partSize := CalcAdaptivePartSize(info.Size())
	objectName := "oss://" + c.params.Bucket + "/" + key
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, oss.CheckpointFileSuffixUploader) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(checkpointDir, name))
		if err != nil {
			continue
		}
		var cp ossUploadCheckpoint
		if json.Unmarshal(data, &cp) != nil {
			continue
		}
		if cp.Magic != oss.CheckpointMagic ||
			cp.Data.FilePath != localPath ||
			cp.Data.FileMeta.Size != info.Size() ||
			cp.Data.FileMeta.LastModified != info.ModTime().String() ||
			cp.Data.ObjectInfo.Name != objectName ||
			cp.Data.PartSize != partSize ||
			cp.Data.UploadInfo.UploadId == "" {
			continue
		}
		encoded, err := json.Marshal(cp.Data)
		if err != nil {
			continue
		}
		sum := md5.Sum(encoded)
		if cp.MD5 != hex.EncodeToString(sum[:]) {
			continue
		}

		paginator := oss.NewListPartsPaginator(c.client, &oss.ListPartsRequest{
			Bucket:   oss.Ptr(c.params.Bucket),
			Key:      oss.Ptr(key),
			UploadId: oss.Ptr(cp.Data.UploadInfo.UploadId),
		})
		checkPartNumber := int32(1)
	outer:
		for paginator.HasNext() {
			page, err := paginator.NextPage(AppCtx)
			if err != nil {
				return 0
			}
			var consecutive bool
			checkPartNumber, consecutive = consecutiveOSSPartOffset(checkPartNumber, page.Parts, partSize)
			if !consecutive {
				break outer
			}
		}
		return int64(checkPartNumber-1) * partSize
	}
	return 0
}

func (c *AliyunOSSClient) UploadFile(localPath, key string, size int64, ckptDir string, onProgress, onTraffic func(int64)) error {
	if size < 0 {
		return NewUploadError("本地文件大小无效: %s", localPath)
	}

	plan := BuildUploadPartPlan(size, EffectiveAdaptiveParallel())
	useCheckpoint := size >= MultipartThreshold && ckptDir != ""
	if useCheckpoint {
		if err := os.MkdirAll(ckptDir, 0o700); err != nil {
			return fmt.Errorf("创建 OSS checkpoint 目录失败: %w", err)
		}
	}

	var reported int64
	var progMu sync.Mutex
	rollbackProgress := func() {
		progMu.Lock()
		n := reported
		reported = 0
		progMu.Unlock()
		if n > 0 && onProgress != nil {
			onProgress(-n)
		}
	}

	err := c.runWithRetry(func() error {
		rollbackProgress()
		resumeBytes := int64(0)
		if useCheckpoint {
			resumeBytes = c.checkpointResumeBytes(localPath, key, ckptDir)
		}
		resumePending := resumeBytes > 0

		uploader := oss.NewUploader(c.client, func(uo *oss.UploaderOptions) {
			uo.PartSize = plan.PartSize
			uo.ParallelNum = plan.Parallel
			uo.LeavePartsOnError = true
			if useCheckpoint {
				uo.EnableCheckpoint = true
				uo.CheckpointDir = ckptDir
			}
		})

		req := &oss.PutObjectRequest{
			Bucket: oss.Ptr(c.params.Bucket),
			Key:    oss.Ptr(key),
			ProgressFn: func(inc, transferred, total int64) {
				if inc <= 0 {
					return
				}
				progMu.Lock()
				reported += inc
				isResume := resumePending && isOSSResumeProgress(resumeBytes, inc, transferred)
				if isResume {
					resumePending = false
				}
				progMu.Unlock()
				if onProgress != nil {
					onProgress(inc)
				}
				if !isResume && onTraffic != nil {
					onTraffic(inc)
				}
			},
		}

		_, uploadErr := uploader.UploadFile(AppCtx, req, localPath)
		if uploadErr != nil && useCheckpoint && isNoSuchUpload(uploadErr) {
			clearOSSUploadCheckpoints(localPath, ckptDir)
		}
		return uploadErr
	})
	if err != nil {
		rollbackProgress()
		return err
	}

	// SDK v1.6.1 does not emit ProgressFn for its internal single-part path.
	progMu.Lock()
	diff := size - reported
	reported = size
	progMu.Unlock()
	if diff > 0 {
		if onProgress != nil {
			onProgress(diff)
		}
		if onTraffic != nil {
			onTraffic(diff)
		}
	}
	return nil
}

func FormatOSSURI(bucket, key string) string {
	return fmt.Sprintf("oss://%s/%s", bucket, strings.TrimLeft(key, "/"))
}
