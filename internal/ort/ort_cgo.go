//go:build cgo

package ort

/*
#cgo CFLAGS: -I/usr/include/onnxruntime
#cgo LDFLAGS: -ldl

#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include <onnxruntime_c_api.h>

static OrtEnv* g_ort_env = NULL;
static const OrtApiBase* (*g_ort_get_api_base)(void) = NULL;
static char* g_ort_load_err = NULL;

// load_ort_api_base resolves OrtGetApiBase from the system libonnxruntime at
// runtime so the binary is not tied to the SONAME symbol version of the
// onnxruntime release it was compiled against.
static const OrtApiBase* load_ort_api_base(void) {
    if (g_ort_get_api_base != NULL) {
        return g_ort_get_api_base();
    }
    void* handle = dlopen("libonnxruntime.so.1", RTLD_LAZY | RTLD_LOCAL);
    if (!handle) {
        handle = dlopen("libonnxruntime.so", RTLD_LAZY | RTLD_LOCAL);
    }
    if (!handle) {
        const char* e = dlerror();
        g_ort_load_err = strdup(e ? e : "libonnxruntime.so.1 not found");
        return NULL;
    }
    void* sym = dlsym(handle, "OrtGetApiBase");
    if (!sym) {
        const char* e = dlerror();
        g_ort_load_err = strdup(e ? e : "OrtGetApiBase not found");
        dlclose(handle);
        return NULL;
    }
    *(void**)(&g_ort_get_api_base) = sym;
    return g_ort_get_api_base();
}

typedef struct {
    const OrtApi* api;
    OrtSessionOptions* opts;
    OrtSession* session;
    OrtMemoryInfo* mem_info;
    char* input_name;
    char* output_name;
    int using_cuda;
} ort_handle;

static char* dup_ort_status(const OrtApi* api, OrtStatus* st) {
    if (!st) return NULL;
    const char* msg = api->GetErrorMessage(st);
    char* out = strdup(msg ? msg : "unknown onnxruntime error");
    api->ReleaseStatus(st);
    return out;
}

static int ort_init_env(char** err_out) {
    if (g_ort_env != NULL) {
        return 0;
    }
    const OrtApiBase* base = load_ort_api_base();
    if (!base) {
        *err_out = strdup(g_ort_load_err ? g_ort_load_err : "failed to load libonnxruntime.so.1");
        return -1;
    }
    const OrtApi* api = base->GetApi(ORT_API_VERSION);
    if (!api) {
        *err_out = strdup("OrtApi version unavailable");
        return -1;
    }
    OrtStatus* st = api->CreateEnv(ORT_LOGGING_LEVEL_FATAL, "computer-use-ort", &g_ort_env);
    if (st) {
        *err_out = dup_ort_status(api, st);
        return -1;
    }
    return 0;
}

static ort_handle* ort_create_session(const char* model_path, int want_cuda, int intra_threads, char** err_out) {
    const OrtApiBase* base = load_ort_api_base();
    if (!base) {
        *err_out = strdup(g_ort_load_err ? g_ort_load_err : "failed to load libonnxruntime.so.1");
        return NULL;
    }
    const OrtApi* api = base->GetApi(ORT_API_VERSION);
    if (!api) {
        *err_out = strdup("OrtApi version unavailable");
        return NULL;
    }
    if (!g_ort_env) {
        *err_out = strdup("OrtEnv not initialized");
        return NULL;
    }

    ort_handle* h = (ort_handle*)calloc(1, sizeof(ort_handle));
    if (!h) {
        *err_out = strdup("out of memory allocating ort_handle");
        return NULL;
    }
    h->api = api;

    OrtStatus* st = api->CreateSessionOptions(&h->opts);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    if (intra_threads > 0) {
        st = api->SetIntraOpNumThreads(h->opts, intra_threads);
        if (st) { api->ReleaseStatus(st); }
    }
    st = api->SetSessionGraphOptimizationLevel(h->opts, ORT_ENABLE_ALL);
    if (st) { api->ReleaseStatus(st); }

    if (want_cuda) {
        OrtCUDAProviderOptionsV2* cuda_opts = NULL;
        st = api->CreateCUDAProviderOptions(&cuda_opts);
        if (!st && cuda_opts) {
            OrtStatus* cst = api->SessionOptionsAppendExecutionProvider_CUDA_V2(h->opts, cuda_opts);
            api->ReleaseCUDAProviderOptions(cuda_opts);
            if (!cst) {
                h->using_cuda = 1;
            } else {
                api->ReleaseStatus(cst);
            }
        } else if (st) {
            api->ReleaseStatus(st);
        }
    }

    st = api->CreateSession(g_ort_env, model_path, h->opts, &h->session);
    if (st && h->using_cuda) {
        // Retry with CPU-only session options if CUDA initialization failed at session creation.
        api->ReleaseStatus(st);
        api->ReleaseSessionOptions(h->opts);
        h->opts = NULL;
        h->using_cuda = 0;

        st = api->CreateSessionOptions(&h->opts);
        if (st) { *err_out = dup_ort_status(api, st); goto fail; }
        if (intra_threads > 0) {
            OrtStatus* tst = api->SetIntraOpNumThreads(h->opts, intra_threads);
            if (tst) api->ReleaseStatus(tst);
        }
        st = api->SetSessionGraphOptimizationLevel(h->opts, ORT_ENABLE_ALL);
        if (st) api->ReleaseStatus(st);
        st = api->CreateSession(g_ort_env, model_path, h->opts, &h->session);
    }
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    st = api->CreateCpuMemoryInfo(OrtArenaAllocator, OrtMemTypeDefault, &h->mem_info);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    size_t in_count = 0, out_count = 0;
    st = api->SessionGetInputCount(h->session, &in_count);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    st = api->SessionGetOutputCount(h->session, &out_count);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    if (in_count != 1 || out_count != 1) {
        *err_out = strdup("model must have exactly 1 input and 1 output tensor");
        goto fail;
    }

    OrtAllocator* alloc = NULL;
    st = api->GetAllocatorWithDefaultOptions(&alloc);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    char* in_name = NULL;
    st = api->SessionGetInputName(h->session, 0, alloc, &in_name);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    h->input_name = strdup(in_name);
    OrtStatus* fst = api->AllocatorFree(alloc, in_name);
    if (fst) api->ReleaseStatus(fst);

    char* out_name = NULL;
    st = api->SessionGetOutputName(h->session, 0, alloc, &out_name);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    h->output_name = strdup(out_name);
    fst = api->AllocatorFree(alloc, out_name);
    if (fst) api->ReleaseStatus(fst);

    return h;

fail:
    if (h->input_name) free(h->input_name);
    if (h->output_name) free(h->output_name);
    if (h->mem_info) api->ReleaseMemoryInfo(h->mem_info);
    if (h->session) api->ReleaseSession(h->session);
    if (h->opts) api->ReleaseSessionOptions(h->opts);
    free(h);
    return NULL;
}

static void ort_destroy_session(ort_handle* h) {
    if (!h) return;
    const OrtApi* api = h->api;
    if (h->input_name) free(h->input_name);
    if (h->output_name) free(h->output_name);
    if (h->mem_info) api->ReleaseMemoryInfo(h->mem_info);
    if (h->session) api->ReleaseSession(h->session);
    if (h->opts) api->ReleaseSessionOptions(h->opts);
    free(h);
}

static int ort_run_float32(
    ort_handle* h,
    const float* in_data,
    size_t in_len,
    const int64_t* in_shape,
    size_t in_rank,
    float** out_data,
    size_t* out_len,
    int64_t* out_shape,
    size_t* out_rank,
    char** err_out
) {
    const OrtApi* api = h->api;
    OrtValue* in_tensor = NULL;
    OrtValue* out_tensor = NULL;
    OrtTensorTypeAndShapeInfo* info = NULL;

    OrtStatus* st = api->CreateTensorWithDataAsOrtValue(
        h->mem_info,
        (void*)in_data,
        in_len * sizeof(float),
        in_shape,
        in_rank,
        ONNX_TENSOR_ELEMENT_DATA_TYPE_FLOAT,
        &in_tensor
    );
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    const char* input_names[1] = { h->input_name };
    const char* output_names[1] = { h->output_name };

    st = api->Run(h->session, NULL, input_names, (const OrtValue* const*)&in_tensor, 1, output_names, 1, &out_tensor);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    st = api->GetTensorTypeAndShape(out_tensor, &info);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    ONNXTensorElementDataType elem_type;
    st = api->GetTensorElementType(info, &elem_type);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    if (elem_type != ONNX_TENSOR_ELEMENT_DATA_TYPE_FLOAT) {
        *err_out = strdup("output tensor is not float32");
        goto fail;
    }

    const OrtMemoryInfo* out_mem_info = NULL;
    st = api->GetTensorMemoryInfo(out_tensor, &out_mem_info);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    OrtMemoryInfoDeviceType out_device_type;
    api->MemoryInfoGetDeviceType(out_mem_info, &out_device_type);
    if (out_device_type != OrtMemoryInfoDeviceType_CPU) {
        *err_out = strdup("output tensor is not in CPU memory; refusing to read device memory");
        goto fail;
    }

    size_t dims_count = 0;
    st = api->GetDimensionsCount(info, &dims_count);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    if (dims_count > 8) {
        *err_out = strdup("output tensor rank exceeds 8");
        goto fail;
    }
    st = api->GetDimensions(info, out_shape, dims_count);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }
    *out_rank = dims_count;

    size_t elem_count = 0;
    st = api->GetTensorShapeElementCount(info, &elem_count);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    float* raw_out = NULL;
    st = api->GetTensorMutableData(out_tensor, (void**)&raw_out);
    if (st) { *err_out = dup_ort_status(api, st); goto fail; }

    float* copy_out = NULL;
    if (elem_count > 0) {
        copy_out = (float*)malloc(elem_count * sizeof(float));
        if (!copy_out) {
            *err_out = strdup("out of memory copying output tensor");
            goto fail;
        }
        memcpy(copy_out, raw_out, elem_count * sizeof(float));
    }

    *out_data = copy_out;
    *out_len = elem_count;

    api->ReleaseTensorTypeAndShapeInfo(info);
    api->ReleaseValue(out_tensor);
    api->ReleaseValue(in_tensor);
    return 0;

fail:
    if (info) api->ReleaseTensorTypeAndShapeInfo(info);
    if (out_tensor) api->ReleaseValue(out_tensor);
    if (in_tensor) api->ReleaseValue(in_tensor);
    return -1;
}
*/
import "C"

import (
	"fmt"
	"sync"
	"unsafe"
)

// Session wraps a single ONNX Runtime inference session backed by system libonnxruntime.so.
type Session struct {
	mu        sync.Mutex
	handle    *C.ort_handle
	usingCUDA bool
}

var (
	ortEnvOnce sync.Once
	ortEnvErr  error
)

// Supported reports whether this binary was built with CGo ONNX Runtime support.
func Supported() bool {
	return true
}

func initORTEnv() error {
	ortEnvOnce.Do(func() {
		var cErr *C.char
		if C.ort_init_env(&cErr) != 0 {
			msg := "failed to initialize ONNX Runtime environment"
			if cErr != nil {
				msg = C.GoString(cErr)
				C.free(unsafe.Pointer(cErr))
			}
			ortEnvErr = fmt.Errorf("ort init env: %s", msg)
		}
	})
	return ortEnvErr
}

// NewSession loads modelPath into an ONNX Runtime session, attempting CUDA first when wantCUDA is true.
func NewSession(modelPath string, wantCUDA bool, intraThreads int) (*Session, error) {
	if err := initORTEnv(); err != nil {
		return nil, err
	}
	cPath := C.CString(modelPath)
	defer C.free(unsafe.Pointer(cPath))

	var cErr *C.char
	cudaInt := C.int(0)
	if wantCUDA {
		cudaInt = 1
	}
	h := C.ort_create_session(cPath, cudaInt, C.int(intraThreads), &cErr)
	if h == nil {
		msg := "failed to create ONNX Runtime session"
		if cErr != nil {
			msg = C.GoString(cErr)
			C.free(unsafe.Pointer(cErr))
		}
		return nil, fmt.Errorf("ort load %q: %s", modelPath, msg)
	}
	return &Session{
		handle:    h,
		usingCUDA: h.using_cuda != 0,
	}, nil
}

// UsingCUDA reports whether this session is executing on the CUDA provider.
func (s *Session) UsingCUDA() bool {
	return s.usingCUDA
}

// RunFloat32 executes a single float32 input -> float32 output inference pass.
func (s *Session) RunFloat32(inData []float32, inShape []int64) ([]float32, []int64, error) {
	if err := validateFloat32Input(inData, inShape); err != nil {
		return nil, nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handle == nil {
		return nil, nil, fmt.Errorf("onnxruntime session is closed")
	}

	var outPtr *C.float
	var outLen C.size_t
	var outShapeBuf [8]C.int64_t
	var outRank C.size_t
	var cErr *C.char

	rc := C.ort_run_float32(
		s.handle,
		(*C.float)(unsafe.Pointer(&inData[0])),
		C.size_t(len(inData)),
		(*C.int64_t)(unsafe.Pointer(&inShape[0])),
		C.size_t(len(inShape)),
		&outPtr,
		&outLen,
		&outShapeBuf[0],
		&outRank,
		&cErr,
	)
	if rc != 0 {
		msg := "onnxruntime inference failed"
		if cErr != nil {
			msg = C.GoString(cErr)
			C.free(unsafe.Pointer(cErr))
		}
		return nil, nil, fmt.Errorf("ort run: %s", msg)
	}
	if outPtr != nil {
		defer C.free(unsafe.Pointer(outPtr))
	}

	n := int(outLen)
	goOut := make([]float32, n)
	if n > 0 && outPtr != nil {
		cSlice := unsafe.Slice((*float32)(unsafe.Pointer(outPtr)), n)
		copy(goOut, cSlice)
	}

	goShape := make([]int64, int(outRank))
	for i := range goShape {
		goShape[i] = int64(outShapeBuf[i])
	}
	return goOut, goShape, nil
}

// Close releases the underlying ONNX Runtime session resources.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handle != nil {
		C.ort_destroy_session(s.handle)
		s.handle = nil
	}
	return nil
}
