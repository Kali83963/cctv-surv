#!/bin/sh
# Export the person detector to ONNX (SPEC-010, ADR-012). Runs in a throwaway container:
#   MSYS_NO_PATHCONV=1 docker run --rm -v cv-modelbuild:/work -v "$PWD/models:/models" \
#     -v "$PWD/scripts:/scripts:ro" python:3.11-slim sh /scripts/export-model.sh
# Downloads (official sources only): the D-FINE repo at a pinned commit, the D-FINE-S COCO
# checkpoint from the D-FINE GitHub release, and CPU PyTorch from download.pytorch.org.
set -eu
DFINE_COMMIT=956d1709314c2c6a4df6f34de232054578a7449f
WEIGHTS_URL=https://github.com/Peterande/storage/releases/download/dfinev1.0/dfine_s_coco.pth
apt-get update -qq >/dev/null && apt-get install -y -qq git >/dev/null
[ -d /work/D-FINE ] || git clone -q https://github.com/Peterande/D-FINE.git /work/D-FINE
cd /work/D-FINE && git fetch -q --depth 1 origin "$DFINE_COMMIT" 2>/dev/null || true; git checkout -q "$DFINE_COMMIT"
# A virtualenv in the work volume survives retries (large downloads can stall).
[ -x /work/venv/bin/python ] || python -m venv /work/venv
. /work/venv/bin/activate
PIP="pip install --progress-bar off --timeout 60 --retries 10"
python -c "import torch" 2>/dev/null || $PIP torch torchvision --index-url https://download.pytorch.org/whl/cpu
# Only what the export path imports (src/ imports tensorboard and faster_coco_eval at load time);
# onnxsim/onnxruntime are needed only for export_onnx.py --simplify/--check.
$PIP faster-coco-eval PyYAML scipy loguru tensorboard onnx
# src/misc/profiler_utils.py imports calflops (FLOP profiling, unused by the export), and calflops
# imports transformers at load time. A stub avoids a large download for code that never runs.
pip uninstall -y -q calflops 2>/dev/null || true
SP=$(python -c "import site; print(site.getsitepackages()[0])")
mkdir -p "$SP/calflops"
printf 'def calculate_flops(*args, **kwargs):\n    raise NotImplementedError("calflops stub (export only)")\n' > "$SP/calflops/__init__.py"
[ -f dfine_s_coco.pth ] || python -c "import urllib.request as u; u.urlretrieve('$WEIGHTS_URL', 'dfine_s_coco.pth')"
sha256sum dfine_s_coco.pth
# export_onnx.py disables the backbone's pretrained download and exports model + postprocessor
# (inputs images, orig_target_sizes; outputs labels, boxes, scores; dynamic batch).
# PyTorch ≥ 2.9 defaults torch.onnx.export to the dynamo exporter, which exhausted an 8 GB Docker
# VM on this model; D-FINE's script was written for the TorchScript exporter, so select it.
git checkout -q -- tools/deployment/export_onnx.py
sed -i 's/do_constant_folding=True,/do_constant_folding=True, dynamo=False,/' tools/deployment/export_onnx.py
# The trace input is a batch of 32, which OOM-killed the export at 6 GB. The batch axis is exported
# as dynamic ("N"). Trace with 2, not 1: the decoder's `if memory.shape[0] > 1: anchors.repeat(N)`
# is frozen by tracing, and only a batch > 1 records the repeat with the dynamic batch size.
sed -i 's/torch.rand(32, 3, 640, 640)/torch.rand(2, 3, 640, 640)/; s/size = torch.tensor(\[\[640, 640\]\])/size = torch.tensor([[640, 640], [640, 640]])/' tools/deployment/export_onnx.py
# --simplify defaults to on and cannot be turned off from the command line; OVMS and Triton
# do not need onnxsim, so skip it.
sed -i 's/    if args.simplify:/    if False:  # onnxsim skipped (export-model.sh)/' tools/deployment/export_onnx.py
grep -q "dynamo=False" tools/deployment/export_onnx.py
grep -q "torch.rand(2, 3, 640, 640)" tools/deployment/export_onnx.py
grep -q "\[640, 640\], \[640, 640\]" tools/deployment/export_onnx.py
grep -q "onnxsim skipped" tools/deployment/export_onnx.py
python tools/deployment/export_onnx.py -c configs/dfine/dfine_hgnetv2_s_coco.yml -r dfine_s_coco.pth
mkdir -p /models/person_detector/1
cp dfine_s_coco.onnx /models/person_detector/1/model.onnx
sha256sum /models/person_detector/1/model.onnx
