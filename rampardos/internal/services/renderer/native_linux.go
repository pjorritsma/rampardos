package renderer

import (
	"maplibre.org/maplibre-native-ffi/bindings/go/maplibre"

	// The release's preset modules link the C library statically. Each
	// links only on its own GOARCH, so both are imported here. They are
	// the glibc presets: the image builds and runs on glibc.
	_ "maplibre.org/maplibre-native-ffi/go-native/linux-gnu-arm64"
	_ "maplibre.org/maplibre-native-ffi/go-native/linux-gnu-x64"
)

// gpuDeviceOptions selects desktop OpenGL explicitly. The library
// defaults to Vulkan whenever a Vulkan driver is installed, and to GLES
// within OpenGL; under Mesa's software drivers both were slower than
// desktop GL on llvmpipe (lavapipe's tail latency in particular).
func gpuDeviceOptions() *maplibre.GPUDeviceOptions {
	b := maplibre.RenderBackendOpenGL
	gl := maplibre.OpenGLClientAPIGL
	return &maplibre.GPUDeviceOptions{Backend: &b, OpenGLClientAPI: &gl}
}
