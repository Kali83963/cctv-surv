// Package infer runs the person detector on an inference server over the KServe v2 /
// Open Inference Protocol gRPC API (SPEC-010 REQ-010-2). Production uses NVIDIA Triton
// (ADR-013); development uses OpenVINO Model Server, which speaks the same protocol (ADR-015).
//
// The model is D-FINE (ADR-012), exported with its postprocessor:
//
//	inputs:  images            FP32  [N,3,640,640]  RGB, 0–1, plain resize (no letterbox)
//	         orig_target_sizes INT64 [N,2]          (width, height) the boxes are scaled to
//	outputs: labels INT64 [N,300], boxes FP32 [N,300,4] (x1,y1,x2,y2), scores FP32 [N,300]
//
// DETR-style models emit at most num_queries boxes with no duplicates to suppress, so
// post-processing is a class and score filter only (no NMS).
package infer

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"campusvision/internal/gen/inferencepb"
	"campusvision/internal/track"
)

// Config describes the model and its thresholds.
type Config struct {
	Model       string  // model name on the server
	Version     string  // "" = server default
	InputW      int     // model input size, 640
	InputH      int     //
	PersonLabel int64   // COCO contiguous label of "person": 0
	MinScore    float64 // discard detections below this score
}

// DefaultConfig is D-FINE-S on COCO.
func DefaultConfig() Config {
	return Config{Model: "person_detector", InputW: 640, InputH: 640, PersonLabel: 0, MinScore: 0.45}
}

// Client is a detector backed by an inference server. It is safe for concurrent use.
type Client struct {
	cfg  Config
	conn *grpc.ClientConn
	svc  inferencepb.GRPCInferenceServiceClient
}

// Dial connects to addr (host:port of the server's gRPC endpoint). Plaintext inside the
// cluster network; mTLS is an M2 deployment task.
func Dial(addr string, cfg Config) (*Client, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(16<<20), grpc.MaxCallSendMsgSize(16<<20)))
	if err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, conn: conn, svc: inferencepb.NewGRPCInferenceServiceClient(conn)}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// WaitReady blocks until the model reports ready or ctx ends.
func (c *Client) WaitReady(ctx context.Context) error {
	for {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		r, err := c.svc.ModelReady(rctx, &inferencepb.ModelReadyRequest{Name: c.cfg.Model, Version: c.cfg.Version})
		cancel()
		if err == nil && r.GetReady() {
			return nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = fmt.Errorf("model %q not ready", c.cfg.Model)
			}
			return fmt.Errorf("waiting for inference server: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

// Preprocess converts packed RGB24 (w×h, already at the model input size) to FP32 CHW in
// 0–1, little-endian, as raw tensor bytes.
func Preprocess(pix []byte, w, h int) []byte {
	plane := w * h
	out := make([]byte, 3*plane*4)
	for i := 0; i < plane; i++ {
		for ch := 0; ch < 3; ch++ {
			v := float32(pix[i*3+ch]) / 255
			binary.LittleEndian.PutUint32(out[(ch*plane+i)*4:], math.Float32bits(v))
		}
	}
	return out
}

// Detect runs the model on one RGB image at the model input size. origW×origH is the pixel
// space the boxes are returned in: pass the camera's calibrated image size so boxes match
// its homography even when the analytics stream has a different resolution.
func (c *Client) Detect(ctx context.Context, pix []byte, w, h, origW, origH int) ([]track.Detection, error) {
	if w != c.cfg.InputW || h != c.cfg.InputH || len(pix) != w*h*3 {
		return nil, fmt.Errorf("infer: image %dx%d (%d B), want %dx%d RGB24", w, h, len(pix), c.cfg.InputW, c.cfg.InputH)
	}
	sizes := make([]byte, 16)
	binary.LittleEndian.PutUint64(sizes[0:], uint64(origW))
	binary.LittleEndian.PutUint64(sizes[8:], uint64(origH))
	req := &inferencepb.ModelInferRequest{
		ModelName:    c.cfg.Model,
		ModelVersion: c.cfg.Version,
		Inputs: []*inferencepb.ModelInferRequest_InferInputTensor{
			{Name: "images", Datatype: "FP32", Shape: []int64{1, 3, int64(h), int64(w)}},
			{Name: "orig_target_sizes", Datatype: "INT64", Shape: []int64{1, 2}},
		},
		Outputs: []*inferencepb.ModelInferRequest_InferRequestedOutputTensor{
			{Name: "labels"}, {Name: "boxes"}, {Name: "scores"},
		},
		RawInputContents: [][]byte{Preprocess(pix, w, h), sizes},
	}
	resp, err := c.svc.ModelInfer(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("infer: %w", err)
	}
	labels, boxes, scores, err := parseOutputs(resp)
	if err != nil {
		return nil, err
	}
	return filter(labels, boxes, scores, c.cfg, float64(origW), float64(origH)), nil
}

// parseOutputs reads the three outputs by name, from raw contents or typed contents.
func parseOutputs(resp *inferencepb.ModelInferResponse) (labels []int64, boxes, scores []float32, err error) {
	raw := resp.GetRawOutputContents()
	for i, o := range resp.GetOutputs() {
		var b []byte
		if i < len(raw) {
			b = raw[i]
		}
		switch o.GetName() {
		case "labels":
			labels, err = int64s(o, b)
		case "boxes":
			boxes, err = float32s(o, b)
		case "scores":
			scores, err = float32s(o, b)
		}
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if len(labels) == 0 && len(scores) == 0 {
		return nil, nil, nil, nil // no queries: empty result
	}
	if len(labels) != len(scores) || len(boxes) != 4*len(scores) {
		return nil, nil, nil, fmt.Errorf("infer: inconsistent outputs: %d labels, %d boxes, %d scores", len(labels), len(boxes), len(scores))
	}
	return labels, boxes, scores, nil
}

func int64s(o *inferencepb.ModelInferResponse_InferOutputTensor, raw []byte) ([]int64, error) {
	if raw == nil {
		if o.GetDatatype() == "INT32" {
			out := make([]int64, 0, len(o.GetContents().GetIntContents()))
			for _, v := range o.GetContents().GetIntContents() {
				out = append(out, int64(v))
			}
			return out, nil
		}
		return o.GetContents().GetInt64Contents(), nil
	}
	switch o.GetDatatype() {
	case "INT64":
		out := make([]int64, len(raw)/8)
		for i := range out {
			out[i] = int64(binary.LittleEndian.Uint64(raw[i*8:]))
		}
		return out, nil
	case "INT32":
		out := make([]int64, len(raw)/4)
		for i := range out {
			out[i] = int64(int32(binary.LittleEndian.Uint32(raw[i*4:])))
		}
		return out, nil
	}
	return nil, fmt.Errorf("infer: output %s has datatype %s, want INT64", o.GetName(), o.GetDatatype())
}

func float32s(o *inferencepb.ModelInferResponse_InferOutputTensor, raw []byte) ([]float32, error) {
	if raw == nil {
		return o.GetContents().GetFp32Contents(), nil
	}
	if o.GetDatatype() != "FP32" {
		return nil, fmt.Errorf("infer: output %s has datatype %s, want FP32", o.GetName(), o.GetDatatype())
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out, nil
}

// filter keeps confident person boxes, clamped to the image and with positive area.
func filter(labels []int64, boxes, scores []float32, cfg Config, w, h float64) []track.Detection {
	clamp := func(v float32, hi float64) float64 { return math.Max(0, math.Min(float64(v), hi)) }
	var out []track.Detection
	for i, l := range labels {
		s := float64(scores[i])
		if l != cfg.PersonLabel || s < cfg.MinScore || math.IsNaN(s) {
			continue
		}
		b := track.Box{X1: clamp(boxes[4*i], w), Y1: clamp(boxes[4*i+1], h), X2: clamp(boxes[4*i+2], w), Y2: clamp(boxes[4*i+3], h)}
		if b.Area() <= 0 {
			continue
		}
		out = append(out, track.Detection{Box: b, Conf: s})
	}
	return out
}
