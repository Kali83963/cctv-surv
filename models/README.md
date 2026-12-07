# Model repository

Layout shared by NVIDIA Triton (production, ADR-013) and OpenVINO Model Server (dev, ADR-015):

```
models/person_detector/
  config.pbtxt      # Triton config (committed)
  1/model.onnx      # D-FINE-S COCO export (NOT committed: build it with scripts/export-model.sh)
```

The model is D-FINE-S trained on COCO (Apache-2.0, ADR-012). The source weights are
`dfine_s_coco.pth` from the official D-FINE GitHub release. Checksums are recorded in
ADR-012 once the model is exported.
