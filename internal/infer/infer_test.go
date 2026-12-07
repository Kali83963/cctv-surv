package infer

import (
	"context"
	"encoding/binary"
	"math"
	"net"
	"testing"

	"google.golang.org/grpc"

	"campusvision/internal/gen/inferencepb"
)

// fakeServer checks the request and returns three queries: a person, a low-score person and a car.
type fakeServer struct {
	inferencepb.UnimplementedGRPCInferenceServiceServer
	t        *testing.T
	typed    bool // answer with typed contents instead of raw bytes
	gotSizes [2]int64
	gotPixel float32
}

func (f *fakeServer) ModelReady(context.Context, *inferencepb.ModelReadyRequest) (*inferencepb.ModelReadyResponse, error) {
	return &inferencepb.ModelReadyResponse{Ready: true}, nil
}

func (f *fakeServer) ModelInfer(_ context.Context, r *inferencepb.ModelInferRequest) (*inferencepb.ModelInferResponse, error) {
	if r.GetModelName() != "person_detector" || len(r.GetInputs()) != 2 || len(r.GetRawInputContents()) != 2 {
		f.t.Errorf("bad request: model %q, %d inputs", r.GetModelName(), len(r.GetInputs()))
	}
	img := r.GetRawInputContents()[0]
	if in := r.GetInputs()[0]; in.GetName() != "images" || in.GetDatatype() != "FP32" || len(img) != 3*8*8*4 {
		f.t.Errorf("images tensor %v %s %d B", in.GetShape(), in.GetDatatype(), len(img))
	}
	f.gotPixel = math.Float32frombits(binary.LittleEndian.Uint32(img[(1*64)*4:])) // G plane, pixel 0
	sz := r.GetRawInputContents()[1]
	f.gotSizes = [2]int64{int64(binary.LittleEndian.Uint64(sz)), int64(binary.LittleEndian.Uint64(sz[8:]))}

	labels := []int64{0, 0, 2}
	boxes := []float32{100, 50, 180, 300, 10, 10, 50, 90, 400, 200, 600, 300}
	scores := []float32{0.91, 0.20, 0.88}
	outs := []*inferencepb.ModelInferResponse_InferOutputTensor{
		{Name: "labels", Datatype: "INT64", Shape: []int64{1, 3}},
		{Name: "boxes", Datatype: "FP32", Shape: []int64{1, 3, 4}},
		{Name: "scores", Datatype: "FP32", Shape: []int64{1, 3}},
	}
	if f.typed {
		outs[0].Contents = &inferencepb.InferTensorContents{Int64Contents: labels}
		outs[1].Contents = &inferencepb.InferTensorContents{Fp32Contents: boxes}
		outs[2].Contents = &inferencepb.InferTensorContents{Fp32Contents: scores}
		return &inferencepb.ModelInferResponse{Outputs: outs}, nil
	}
	raw := make([][]byte, 3)
	for _, l := range labels {
		raw[0] = binary.LittleEndian.AppendUint64(raw[0], uint64(l))
	}
	for _, v := range boxes {
		raw[1] = binary.LittleEndian.AppendUint32(raw[1], math.Float32bits(v))
	}
	for _, v := range scores {
		raw[2] = binary.LittleEndian.AppendUint32(raw[2], math.Float32bits(v))
	}
	return &inferencepb.ModelInferResponse{Outputs: outs, RawOutputContents: raw}, nil
}

func startFake(t *testing.T, f *fakeServer) string {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	inferencepb.RegisterGRPCInferenceServiceServer(s, f)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

// REQ-010-2: request tensors, output parsing (raw and typed), person/score filter, clamping.
func TestDetectAgainstFakeServer(t *testing.T) {
	for _, typed := range []bool{false, true} {
		f := &fakeServer{t: t, typed: typed}
		cfg := DefaultConfig()
		cfg.InputW, cfg.InputH = 8, 8
		c, err := Dial(startFake(t, f), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.WaitReady(context.Background()); err != nil {
			t.Fatal(err)
		}
		pix := make([]byte, 8*8*3)
		pix[1] = 255 // pixel 0, green
		dets, err := c.Detect(context.Background(), pix, 8, 8, 1280, 720)
		if err != nil {
			t.Fatal(err)
		}
		if f.gotSizes != [2]int64{1280, 720} || f.gotPixel != 1 {
			t.Fatalf("orig sizes %v, G pixel %v", f.gotSizes, f.gotPixel)
		}
		if len(dets) != 1 || dets[0].Box.X1 != 100 || dets[0].Box.Y2 != 300 || math.Abs(dets[0].Conf-0.91) > 1e-6 {
			t.Fatalf("typed=%v: detections %+v, want the single confident person", typed, dets)
		}
		_ = c.Close()
	}
}

func TestDetectRejectsWrongSize(t *testing.T) {
	c := &Client{cfg: DefaultConfig()}
	if _, err := c.Detect(context.Background(), make([]byte, 10), 2, 2, 1, 1); err == nil {
		t.Fatal("wrong input size accepted")
	}
}

func TestFilterClampsToImage(t *testing.T) {
	dets := filter([]int64{0, 0}, []float32{-5, -5, 50, 2000, 700, 10, 900, 20}, []float32{0.9, 0.9}, DefaultConfig(), 640, 480)
	if len(dets) != 1 || dets[0].Box.X1 != 0 || dets[0].Box.Y2 != 480 {
		t.Fatalf("%+v (second box lies outside the image and must be dropped)", dets)
	}
}
