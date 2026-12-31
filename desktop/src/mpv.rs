//! Zero-copy libmpv playback and OpenGL-to-Slint rendering bridge.
//!
//! Video frames are decoded/rendered by libmpv directly into an OpenGL FBO
//! texture on the Slint rendering thread and handed to Slint as a borrowed
//! OpenGL texture, so no pixels are ever copied through the CPU.

#![allow(dead_code)]

use std::collections::VecDeque;
use std::ffi::{CStr, CString, c_char, c_double, c_int, c_void};
use std::num::NonZeroU32;
use std::ptr;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicPtr, AtomicU32, Ordering};

use anyhow::{Result, bail};
use glow::HasContext;
use parking_lot::Mutex;

mod ffi {
    use super::{CStr, c_char, c_double, c_int, c_void};

    #[repr(C)]
    pub struct MpvHandle {
        _private: [u8; 0],
    }

    #[repr(C)]
    pub struct MpvRenderContext {
        _private: [u8; 0],
    }

    // libmpv error/format/event enums (exact values from /usr/include/mpv/client.h).
    pub const MPV_FORMAT_NONE: c_int = 0;
    pub const MPV_FORMAT_STRING: c_int = 1;
    pub const MPV_FORMAT_OSD_STRING: c_int = 2;
    pub const MPV_FORMAT_FLAG: c_int = 3;
    pub const MPV_FORMAT_INT64: c_int = 4;
    pub const MPV_FORMAT_DOUBLE: c_int = 5;
    pub const MPV_FORMAT_NODE: c_int = 6;
    pub const MPV_FORMAT_NODE_ARRAY: c_int = 7;
    pub const MPV_FORMAT_NODE_MAP: c_int = 8;
    pub const MPV_FORMAT_BYTE_ARRAY: c_int = 9;

    pub const MPV_ERROR_OPTION_NOT_FOUND: c_int = -5;

    pub const MPV_EVENT_NONE: c_int = 0;
    pub const MPV_EVENT_SHUTDOWN: c_int = 1;
    pub const MPV_EVENT_LOG_MESSAGE: c_int = 2;
    pub const MPV_EVENT_GET_PROPERTY_REPLY: c_int = 3;
    pub const MPV_EVENT_SET_PROPERTY_REPLY: c_int = 4;
    pub const MPV_EVENT_COMMAND_REPLY: c_int = 5;
    pub const MPV_EVENT_START_FILE: c_int = 6;
    pub const MPV_EVENT_END_FILE: c_int = 7;
    pub const MPV_EVENT_FILE_LOADED: c_int = 8;
    pub const MPV_EVENT_IDLE: c_int = 11;
    pub const MPV_EVENT_TICK: c_int = 14;
    pub const MPV_EVENT_CLIENT_MESSAGE: c_int = 16;
    pub const MPV_EVENT_VIDEO_RECONFIG: c_int = 17;
    pub const MPV_EVENT_AUDIO_RECONFIG: c_int = 18;
    pub const MPV_EVENT_SEEK: c_int = 20;
    pub const MPV_EVENT_PLAYBACK_RESTART: c_int = 21;
    pub const MPV_EVENT_PROPERTY_CHANGE: c_int = 22;
    pub const MPV_EVENT_QUEUE_OVERFLOW: c_int = 24;
    pub const MPV_EVENT_HOOK: c_int = 25;

    pub const MPV_END_FILE_REASON_EOF: c_int = 0;
    pub const MPV_END_FILE_REASON_STOP: c_int = 2;
    pub const MPV_END_FILE_REASON_QUIT: c_int = 3;
    pub const MPV_END_FILE_REASON_ERROR: c_int = 4;
    pub const MPV_END_FILE_REASON_REDIRECT: c_int = 5;

    // libmpv render API enums (exact values from /usr/include/mpv/render.h).
    pub const MPV_RENDER_PARAM_INVALID: c_int = 0;
    pub const MPV_RENDER_PARAM_API_TYPE: c_int = 1;
    pub const MPV_RENDER_PARAM_OPENGL_INIT_PARAMS: c_int = 2;
    pub const MPV_RENDER_PARAM_OPENGL_FBO: c_int = 3;
    pub const MPV_RENDER_PARAM_FLIP_Y: c_int = 4;
    pub const MPV_RENDER_PARAM_DEPTH: c_int = 5;
    pub const MPV_RENDER_PARAM_ICC_PROFILE: c_int = 6;
    pub const MPV_RENDER_PARAM_AMBIENT_LIGHT: c_int = 7;
    pub const MPV_RENDER_PARAM_X11_DISPLAY: c_int = 8;
    pub const MPV_RENDER_PARAM_WL_DISPLAY: c_int = 9;
    pub const MPV_RENDER_PARAM_ADVANCED_CONTROL: c_int = 10;
    pub const MPV_RENDER_PARAM_NEXT_FRAME_INFO: c_int = 11;
    pub const MPV_RENDER_PARAM_BLOCK_FOR_TARGET_TIME: c_int = 12;
    pub const MPV_RENDER_PARAM_SKIP_RENDERING: c_int = 13;
    pub const MPV_RENDER_PARAM_DRM_DISPLAY: c_int = 14;
    pub const MPV_RENDER_PARAM_DRM_DRAW_SURFACE_SIZE: c_int = 15;
    pub const MPV_RENDER_PARAM_DRM_DISPLAY_V2: c_int = 16;
    pub const MPV_RENDER_PARAM_SW_SIZE: c_int = 17;
    pub const MPV_RENDER_PARAM_SW_FORMAT: c_int = 18;
    pub const MPV_RENDER_PARAM_SW_STRIDE: c_int = 19;
    pub const MPV_RENDER_PARAM_SW_POINTER: c_int = 20;
    pub const MPV_RENDER_PARAM_D3D11_INIT_PARAMS: c_int = 21;
    pub const MPV_RENDER_PARAM_D3D11_FBO: c_int = 22;

    pub const MPV_RENDER_UPDATE_FRAME: u64 = 1 << 0;

    pub const MPV_RENDER_API_TYPE_OPENGL: &CStr = c"opengl";

    pub type MpvRenderUpdateFn = unsafe extern "C" fn(*mut c_void);
    pub type MpvGetProcAddressFn = unsafe extern "C" fn(*mut c_void, *const c_char) -> *mut c_void;

    /// `mpv_opengl_init_params` from render_gl.h.
    #[repr(C)]
    #[derive(Debug, Clone, Copy)]
    pub struct MpvOpenGLInitParams {
        pub get_proc_address: Option<MpvGetProcAddressFn>,
        pub get_proc_address_ctx: *mut c_void,
    }

    /// `mpv_opengl_fbo` from render_gl.h.
    #[repr(C)]
    #[derive(Debug, Clone, Copy, Default)]
    pub struct MpvOpenGLFbo {
        pub fbo: c_int,
        pub w: c_int,
        pub h: c_int,
        pub internal_format: c_int,
    }

    /// `mpv_render_param` from render.h.
    #[repr(C)]
    #[derive(Debug, Clone, Copy)]
    pub struct MpvRenderParam {
        pub type_: c_int,
        pub data: *mut c_void,
    }

    /// `mpv_event` from client.h.
    #[repr(C)]
    #[derive(Debug, Clone, Copy)]
    pub struct MpvEvent {
        pub event_id: c_int,
        pub error: c_int,
        pub reply_userdata: u64,
        pub data: *mut c_void,
    }

    /// `mpv_event_end_file` from client.h (used for EOF/error events).
    #[repr(C)]
    #[derive(Debug, Clone, Copy)]
    pub struct MpvEventEndFile {
        pub reason: c_int,
        pub error: c_int,
        pub playlist_entry_id: i64,
        pub playlist_insert_id: i64,
        pub playlist_insert_num_entries: c_int,
    }

    unsafe extern "C" {
        pub fn mpv_create() -> *mut MpvHandle;
        pub fn mpv_initialize(ctx: *mut MpvHandle) -> c_int;
        pub fn mpv_terminate_destroy(ctx: *mut MpvHandle);
        pub fn mpv_set_option_string(
            ctx: *mut MpvHandle,
            name: *const c_char,
            data: *const c_char,
        ) -> c_int;
        pub fn mpv_set_property_string(
            ctx: *mut MpvHandle,
            name: *const c_char,
            data: *const c_char,
        ) -> c_int;
        pub fn mpv_set_property(
            ctx: *mut MpvHandle,
            name: *const c_char,
            format: c_int,
            data: *mut c_void,
        ) -> c_int;
        pub fn mpv_set_property_async(
            ctx: *mut MpvHandle,
            reply_userdata: u64,
            name: *const c_char,
            format: c_int,
            data: *mut c_void,
        ) -> c_int;
        pub fn mpv_get_property(
            ctx: *mut MpvHandle,
            name: *const c_char,
            format: c_int,
            data: *mut c_void,
        ) -> c_int;
        pub fn mpv_command(ctx: *mut MpvHandle, args: *const *const c_char) -> c_int;
        pub fn mpv_command_async(
            ctx: *mut MpvHandle,
            reply_userdata: u64,
            args: *const *const c_char,
        ) -> c_int;
        pub fn mpv_wait_event(ctx: *mut MpvHandle, timeout: c_double) -> *mut MpvEvent;
        pub fn mpv_free(data: *mut c_void);
        pub fn mpv_error_string(error: c_int) -> *const c_char;

        pub fn mpv_render_context_create(
            res: *mut *mut MpvRenderContext,
            mpv: *mut MpvHandle,
            params: *mut MpvRenderParam,
        ) -> c_int;
        pub fn mpv_render_context_set_update_callback(
            ctx: *mut MpvRenderContext,
            callback: Option<MpvRenderUpdateFn>,
            callback_ctx: *mut c_void,
        );
        pub fn mpv_render_context_update(ctx: *mut MpvRenderContext) -> u64;
        pub fn mpv_render_context_render(
            ctx: *mut MpvRenderContext,
            params: *mut MpvRenderParam,
        ) -> c_int;
        pub fn mpv_render_context_free(ctx: *mut MpvRenderContext);
    }
}

/// Playback state snapshot returned by [`MpvPlayer::poll_state`].
#[derive(Debug, Clone, Default)]
pub struct MpvState {
    pub playing: bool,
    pub paused: bool,
    pub buffering: bool,
    pub ready: bool,
    pub eof: bool,
    pub position_sec: f64,
    pub duration_sec: f64,
    pub volume: f64,
    pub muted: bool,
    pub speed: f64,
    pub video_w: u32,
    pub video_h: u32,
    pub file_loaded_gen: u64,
    pub error: String,
}

/// Thread-safe `Arc`-wrapped libmpv handle.
pub type MpvHandle = MpvPlayer;

struct MpvRaw(*mut ffi::MpvHandle);

// The raw mpv handle is only ever accessed while holding `MpvPlayer::inner`.
unsafe impl Send for MpvRaw {}

impl Drop for MpvRaw {
    fn drop(&mut self) {
        if !self.0.is_null() {
            unsafe {
                ffi::mpv_terminate_destroy(self.0);
            }
            self.0 = ptr::null_mut();
        }
    }
}

#[derive(Clone, Copy)]
enum AsyncProp {
    Paused = 0,
    Volume = 1,
    Muted = 2,
    Speed = 3,
}

struct PlayerInner {
    raw: MpvRaw,
    state: MpvState,
    /// FIFO of queued async property sets for optimistic state tracking.
    pending_property_sets: VecDeque<AsyncProp>,
    pending_property_counts: [u32; 4],
}

impl PlayerInner {
    fn queue_async_property(&mut self, prop: AsyncProp) {
        self.pending_property_sets.push_back(prop);
        self.pending_property_counts[prop as usize] += 1;
    }

    fn resolve_async_property(&mut self) {
        if let Some(prop) = self.pending_property_sets.pop_front() {
            let count = &mut self.pending_property_counts[prop as usize];
            *count = count.saturating_sub(1);
        }
    }

    fn is_property_pending(&self, prop: AsyncProp) -> bool {
        self.pending_property_counts[prop as usize] > 0
    }
}

pub struct MpvPlayer {
    inner: Mutex<PlayerInner>,
    release_surface: AtomicBool,
    /// Lock-free copies of the current video dimensions for the render thread.
    video_w: AtomicU32,
    video_h: AtomicU32,
}

const FATAL_CMD_USERDATA: u64 = 1;

// Property names and common options as C string literals.
const P_PAUSE: &CStr = c"pause";
const P_PAUSED_FOR_CACHE: &CStr = c"paused-for-cache";
const P_TIME_POS: &CStr = c"time-pos";
const P_DURATION: &CStr = c"duration";
const P_VOLUME: &CStr = c"volume";
const P_MUTE: &CStr = c"mute";
const P_SPEED: &CStr = c"speed";
const P_WIDTH: &CStr = c"width";
const P_HEIGHT: &CStr = c"height";
const P_DWIDTH: &CStr = c"dwidth";
const P_DHEIGHT: &CStr = c"dheight";
const P_IDLE_ACTIVE: &CStr = c"idle-active";
const P_EOF_REACHED: &CStr = c"eof-reached";
const P_SUB_DELAY: &CStr = c"sub-delay";
const P_SUB_SCALE: &CStr = c"sub-scale";
const P_SUB_POS: &CStr = c"sub-pos";
const P_HWDEC: &CStr = c"hwdec";

fn mpv_error_string_string(code: c_int) -> String {
    unsafe {
        let ptr = ffi::mpv_error_string(code);
        if ptr.is_null() {
            format!("mpv error {code}")
        } else {
            CStr::from_ptr(ptr).to_string_lossy().into_owned()
        }
    }
}

fn check_mpv(code: c_int, context: &str) -> Result<()> {
    if code < 0 {
        bail!("{context}: {}", mpv_error_string_string(code));
    }
    Ok(())
}

fn cstring(value: &str) -> Result<CString> {
    CString::new(value).map_err(|_| anyhow::anyhow!("string contains an interior NUL byte"))
}

/// Sets an optional pre-initialize option, tolerating libmpv builds that do
/// not know about the option (`MPV_ERROR_OPTION_NOT_FOUND`) while still
/// failing on any other error.
unsafe fn set_option_optional(
    h: *mut ffi::MpvHandle,
    name: &CStr,
    value: &CStr,
) -> Result<()> {
    let code = unsafe { ffi::mpv_set_option_string(h, name.as_ptr(), value.as_ptr()) };
    if code == ffi::MPV_ERROR_OPTION_NOT_FOUND {
        return Ok(());
    }
    check_mpv(code, &format!("set option {}", name.to_string_lossy()))
}

unsafe fn get_flag(h: *mut ffi::MpvHandle, name: &CStr) -> Option<bool> {
    let mut value: c_int = 0;
    let code = unsafe {
        ffi::mpv_get_property(
            h,
            name.as_ptr(),
            ffi::MPV_FORMAT_FLAG,
            (&mut value as *mut c_int).cast::<c_void>(),
        )
    };
    (code >= 0).then_some(value != 0)
}

unsafe fn get_i64(h: *mut ffi::MpvHandle, name: &CStr) -> Option<i64> {
    let mut value: i64 = 0;
    let code = unsafe {
        ffi::mpv_get_property(
            h,
            name.as_ptr(),
            ffi::MPV_FORMAT_INT64,
            (&mut value as *mut i64).cast::<c_void>(),
        )
    };
    (code >= 0).then_some(value)
}

unsafe fn get_double(h: *mut ffi::MpvHandle, name: &CStr) -> Option<f64> {
    let mut value: c_double = 0.0;
    let code = unsafe {
        ffi::mpv_get_property(
            h,
            name.as_ptr(),
            ffi::MPV_FORMAT_DOUBLE,
            (&mut value as *mut c_double).cast::<c_void>(),
        )
    };
    (code >= 0).then_some(value)
}

unsafe fn set_flag(h: *mut ffi::MpvHandle, name: &CStr, enabled: bool) -> Result<()> {
    let mut value: c_int = i32::from(enabled);
    let code = unsafe {
        ffi::mpv_set_property(
            h,
            name.as_ptr(),
            ffi::MPV_FORMAT_FLAG,
            (&mut value as *mut c_int).cast::<c_void>(),
        )
    };
    check_mpv(code, &format!("set property {}", name.to_string_lossy()))
}

unsafe fn set_double(h: *mut ffi::MpvHandle, name: &CStr, value: f64) -> Result<()> {
    let mut value: c_double = value;
    let code = unsafe {
        ffi::mpv_set_property(
            h,
            name.as_ptr(),
            ffi::MPV_FORMAT_DOUBLE,
            (&mut value as *mut c_double).cast::<c_void>(),
        )
    };
    check_mpv(code, &format!("set property {}", name.to_string_lossy()))
}

unsafe fn set_string(h: *mut ffi::MpvHandle, name: &CStr, value: &CStr) -> Result<()> {
    let code = unsafe { ffi::mpv_set_property_string(h, name.as_ptr(), value.as_ptr()) };
    check_mpv(code, &format!("set property {}", name.to_string_lossy()))
}

unsafe fn set_flag_async(h: *mut ffi::MpvHandle, name: &CStr, enabled: bool) -> Result<()> {
    let mut value: c_int = i32::from(enabled);
    let code = unsafe {
        ffi::mpv_set_property_async(
            h,
            0,
            name.as_ptr(),
            ffi::MPV_FORMAT_FLAG,
            (&mut value as *mut c_int).cast::<c_void>(),
        )
    };
    check_mpv(code, &format!("set property async {}", name.to_string_lossy()))
}

unsafe fn set_double_async(h: *mut ffi::MpvHandle, name: &CStr, value: f64) -> Result<()> {
    let mut value: c_double = value;
    let code = unsafe {
        ffi::mpv_set_property_async(
            h,
            0,
            name.as_ptr(),
            ffi::MPV_FORMAT_DOUBLE,
            (&mut value as *mut c_double).cast::<c_void>(),
        )
    };
    check_mpv(code, &format!("set property async {}", name.to_string_lossy()))
}

unsafe fn set_string_async(h: *mut ffi::MpvHandle, name: &CStr, value: &CStr) -> Result<()> {
    // MPV_FORMAT_STRING takes `char**` (pointer to a NUL-terminated `const char*`),
    // NOT `const char*` directly. libmpv copies the string before returning.
    let mut ptr: *const c_char = value.as_ptr();
    let code = unsafe {
        ffi::mpv_set_property_async(
            h,
            0,
            name.as_ptr(),
            ffi::MPV_FORMAT_STRING,
            (&mut ptr as *mut *const c_char).cast::<c_void>(),
        )
    };
    check_mpv(code, &format!("set property async {}", name.to_string_lossy()))
}

unsafe fn read_video_dimensions(h: *mut ffi::MpvHandle) -> (u32, u32) {
    let width = unsafe {
        get_i64(h, P_WIDTH)
            .or_else(|| get_i64(h, P_DWIDTH))
            .unwrap_or(0)
    };
    let height = unsafe {
        get_i64(h, P_HEIGHT)
            .or_else(|| get_i64(h, P_DHEIGHT))
            .unwrap_or(0)
    };
    (width.max(0) as u32, height.max(0) as u32)
}

impl MpvPlayer {
    /// Creates and initializes a libmpv instance.
    ///
    /// `hardware_decode` is opt-in: when false mpv is forced to `hwdec=no`.
    pub fn new(hardware_decode: bool) -> Result<Arc<Self>> {
        let raw = unsafe { ffi::mpv_create() };
        if raw.is_null() {
            bail!("mpv_create returned a null handle");
        }

        let init_result = (|| -> Result<()> {
            let options: &[(&CStr, &CStr)] = &[
                (c"config", c"no"),
                (c"load-scripts", c"no"),
                (c"vo", c"libmpv"),
                (c"keep-open", c"yes"),
                (c"idle", c"yes"),
                (c"terminal", c"no"),
                (c"audio-display", c"no"),
                (c"osd-level", c"0"),
                (c"input-default-bindings", c"no"),
                (c"input-vo-keyboard", c"no"),
                (c"hwdec", if hardware_decode { c"auto-safe" } else { c"no" }),
                (c"cache", c"yes"),
                (c"demuxer-max-bytes", c"24MiB"),
                (c"demuxer-max-back-bytes", c"6MiB"),
                (c"demuxer-donate-buffer", c"no"),
                (c"cache-secs", c"20"),
                (c"vd-lavc-threads", c"4"),
                (c"vd-lavc-dr", c"no"),
                (c"fbo-format", c"rgba8"),
                (c"sub-auto", c"no"),
                (c"sub-font-size", c"44"),
                (c"sub-pos", c"92"),
            ];

            for (name, value) in options {
                let code =
                    unsafe { ffi::mpv_set_option_string(raw, name.as_ptr(), value.as_ptr()) };
                check_mpv(code, &format!("set option {}", name.to_string_lossy()))?;
            }

            // Optional lean flags (best-effort across libmpv versions):
            // - disable built-in OSC/ytdl scripts
            // - disable GL/CUDA hwdec interop probing when hardware_decode is off
            let optional: &[(&CStr, &CStr)] = if hardware_decode {
                &[(c"osc", c"no"), (c"ytdl", c"no")]
            } else {
                &[
                    (c"osc", c"no"),
                    (c"ytdl", c"no"),
                    (c"gpu-hwdec-interop", c"no"),
                ]
            };
            for (name, value) in optional {
                unsafe {
                    ffi::mpv_set_option_string(raw, name.as_ptr(), value.as_ptr());
                }
            }

            // Disable all built-in LuaJIT scripts & bound libass subtitle caches
            // (best-effort: some older libmpv builds lack individual flags).
            for (name, value) in [
                (c"load-stats-overlay", c"no"),
                (c"load-select", c"no"),
                (c"load-positioning", c"no"),
                (c"load-console", c"no"),
                (c"load-context-menu", c"no"),
                (c"load-commands", c"no"),
                (c"load-auto-profiles", c"no"),
                (c"sub-bitmap-max-size", c"16"),
                (c"sub-glyph-limit", c"4000"),
                (c"sub-ass-prune-delay", c"30"),
            ] {
                unsafe { set_option_optional(raw, name, value)? };
            }

            let code = unsafe { ffi::mpv_initialize(raw) };
            check_mpv(code, "mpv_initialize")?;
            Ok(())
        })();

        if let Err(err) = init_result {
            unsafe {
                ffi::mpv_terminate_destroy(raw);
            }
            return Err(err);
        }

        let player = Arc::new(Self {
            inner: Mutex::new(PlayerInner {
                raw: MpvRaw(raw),
                state: MpvState::default(),
                pending_property_sets: VecDeque::new(),
                pending_property_counts: [0; 4],
            }),
            release_surface: AtomicBool::new(false),
            video_w: AtomicU32::new(0),
            video_h: AtomicU32::new(0),
        });
        // Populate initial property values (volume/speed etc.).
        let _ = player.poll_state();
        Ok(player)
    }

    fn raw_handle(&self) -> *mut ffi::MpvHandle {
        self.inner.lock().raw.0
    }

    fn set_error_internal(&self, message: impl Into<String>) {
        self.inner.lock().state.error = message.into();
    }

    fn run_command_async_locked(inner: &PlayerInner, args: &[&str]) -> Result<()> {
        let c_args = args
            .iter()
            .map(|arg| cstring(arg))
            .collect::<Result<Vec<_>>>()?;
        let mut ptrs: Vec<*const c_char> = c_args.iter().map(|arg| arg.as_ptr()).collect();
        ptrs.push(ptr::null());
        let code = unsafe { ffi::mpv_command_async(inner.raw.0, 0, ptrs.as_ptr()) };
        check_mpv(code, "mpv_command_async")
    }

    /// Loads a URL/file replacing the current playlist entry, optionally starting at `start_seconds`.
    pub fn load_url(&self, url: &str, start_seconds: f64) -> Result<()> {
        let url_c = cstring(url)?;
        let start_arg = if start_seconds.is_finite() && start_seconds > 0.0 {
            Some(cstring(&format!("start={start_seconds:.3}"))?)
        } else {
            None
        };

        let mut ptrs: Vec<*const c_char> = vec![
            c"loadfile".as_ptr(),
            url_c.as_ptr(),
            c"replace".as_ptr(),
            c"-1".as_ptr(),
        ];
        if let Some(start_arg) = &start_arg {
            ptrs.push(start_arg.as_ptr());
        }
        ptrs.push(ptr::null());

        let mut inner = self.inner.lock();
        let code = unsafe {
            ffi::mpv_command_async(inner.raw.0, FATAL_CMD_USERDATA, ptrs.as_ptr())
        };
        if let Err(err) = check_mpv(code, "loadfile") {
            inner.state.error = err.to_string();
            return Err(err);
        }

        let start = if start_seconds.is_finite() {
            start_seconds.max(0.0)
        } else {
            0.0
        };
        inner.state.playing = true;
        inner.state.paused = false;
        inner.state.buffering = false;
        inner.state.ready = false;
        inner.state.eof = false;
        inner.state.position_sec = start;
        inner.state.duration_sec = 0.0;
        inner.state.video_w = 0;
        inner.state.video_h = 0;
        inner.state.error.clear();
        self.video_w.store(0, Ordering::Relaxed);
        self.video_h.store(0, Ordering::Relaxed);
        Ok(())
    }

    /// Stops playback and unloads the current file.
    pub fn stop(&self) {
        let mut inner = self.inner.lock();
        let _ = Self::run_command_async_locked(&inner, &["stop"]);
        inner.state.playing = false;
        inner.state.paused = false;
        inner.state.buffering = false;
        inner.state.ready = false;
        inner.state.eof = false;
        inner.state.position_sec = 0.0;
        inner.state.duration_sec = 0.0;
        inner.state.video_w = 0;
        inner.state.video_h = 0;
        inner.state.error.clear();
        self.video_w.store(0, Ordering::Relaxed);
        self.video_h.store(0, Ordering::Relaxed);
        self.release_surface.store(true, Ordering::Release);
    }

    /// Pauses or resumes playback.
    pub fn set_paused(&self, paused: bool) {
        let mut inner = self.inner.lock();
        if unsafe { set_flag_async(inner.raw.0, P_PAUSE, paused) }.is_ok() {
            inner.state.paused = paused;
            inner.queue_async_property(AsyncProp::Paused);
        } else if unsafe { set_flag(inner.raw.0, P_PAUSE, paused) }.is_ok() {
            inner.state.paused = paused;
        }
    }

    /// Toggles the paused state.
    pub fn toggle_pause(&self) {
        let mut inner = self.inner.lock();
        let next = !inner.state.paused;
        if unsafe { set_flag_async(inner.raw.0, P_PAUSE, next) }.is_ok() {
            inner.state.paused = next;
            inner.queue_async_property(AsyncProp::Paused);
        } else if unsafe { set_flag(inner.raw.0, P_PAUSE, next) }.is_ok() {
            inner.state.paused = next;
        }
    }

    /// Seeks to an absolute timestamp in seconds.
    pub fn seek_absolute(&self, seconds: f64) {
        if !seconds.is_finite() {
            return;
        }
        let target = format!("{:.3}", seconds.max(0.0));
        let mut inner = self.inner.lock();
        if Self::run_command_async_locked(&inner, &["seek", &target, "absolute"]).is_ok() {
            inner.state.position_sec = seconds.max(0.0);
            inner.state.eof = false;
        }
    }

    /// Seeks relative to the current position (positive forward, negative backward).
    pub fn seek_relative(&self, delta_seconds: f64) {
        if !delta_seconds.is_finite() || delta_seconds == 0.0 {
            return;
        }
        let delta = format!("{delta_seconds:.3}");
        let mut inner = self.inner.lock();
        if Self::run_command_async_locked(&inner, &["seek", &delta, "relative"]).is_ok() {
            let new_pos = (inner.state.position_sec + delta_seconds).max(0.0);
            let new_pos = if inner.state.duration_sec > 0.0 {
                new_pos.min(inner.state.duration_sec)
            } else {
                new_pos
            };
            inner.state.position_sec = new_pos;
            inner.state.eof = false;
        }
    }

    /// Sets volume in the 0..=100 range.
    pub fn set_volume(&self, vol_0_to_100: f64) {
        if !vol_0_to_100.is_finite() {
            return;
        }
        let volume = vol_0_to_100.clamp(0.0, 100.0);
        let mut inner = self.inner.lock();
        if unsafe { set_double_async(inner.raw.0, P_VOLUME, volume) }.is_ok() {
            inner.state.volume = volume;
            inner.queue_async_property(AsyncProp::Volume);
        } else if unsafe { set_double(inner.raw.0, P_VOLUME, volume) }.is_ok() {
            inner.state.volume = volume;
        }
    }

    /// Mutes or unmutes audio.
    pub fn set_muted(&self, muted: bool) {
        let mut inner = self.inner.lock();
        if unsafe { set_flag_async(inner.raw.0, P_MUTE, muted) }.is_ok() {
            inner.state.muted = muted;
            inner.queue_async_property(AsyncProp::Muted);
        } else if unsafe { set_flag(inner.raw.0, P_MUTE, muted) }.is_ok() {
            inner.state.muted = muted;
        }
    }

    /// Sets playback speed.
    pub fn set_speed(&self, speed: f64) {
        if !speed.is_finite() || speed <= 0.0 {
            return;
        }
        let speed = speed.clamp(0.01, 100.0);
        let mut inner = self.inner.lock();
        if unsafe { set_double_async(inner.raw.0, P_SPEED, speed) }.is_ok() {
            inner.state.speed = speed;
            inner.queue_async_property(AsyncProp::Speed);
        } else if unsafe { set_double(inner.raw.0, P_SPEED, speed) }.is_ok() {
            inner.state.speed = speed;
        }
    }

    /// Enables/disables hardware decoding (`auto-safe` vs `no`).
    pub fn set_hwdec(&self, enabled: bool) {
        let value = if enabled { c"auto-safe" } else { c"no" };
        let inner = self.inner.lock();
        let _ = unsafe { set_string(inner.raw.0, P_HWDEC, value) };
    }

    /// Adds an external subtitle file/URL and selects it.
    pub fn load_subtitle(&self, path_or_url: &str) {
        let inner = self.inner.lock();
        let _ = Self::run_command_async_locked(&inner, &["sub-add", path_or_url, "select"]);
    }

    /// Disables and removes the active external subtitle track (if any).
    pub fn clear_subtitles(&self) {
        let inner = self.inner.lock();
        // Remove the currently selected external track BEFORE clearing `sid`,
        // because `sub-remove` with no ID removes the active track (and fails
        // if `sid` is already "no", which previously leaked external tracks).
        let _ = Self::run_command_async_locked(&inner, &["sub-remove"]);
        let _ = unsafe { set_string(inner.raw.0, c"sid", c"no") };
    }

    /// Sets subtitle delay in seconds.
    pub fn set_sub_delay(&self, seconds: f64) {
        if !seconds.is_finite() {
            return;
        }
        let inner = self.inner.lock();
        if unsafe { set_double_async(inner.raw.0, P_SUB_DELAY, seconds) }.is_err() {
            let _ = unsafe { set_double(inner.raw.0, P_SUB_DELAY, seconds) };
        }
    }

    /// Sets subtitle scale factor.
    pub fn set_sub_scale(&self, scale: f64) {
        if !scale.is_finite() || scale <= 0.0 {
            return;
        }
        let inner = self.inner.lock();
        if unsafe { set_double_async(inner.raw.0, P_SUB_SCALE, scale) }.is_err() {
            let _ = unsafe { set_double(inner.raw.0, P_SUB_SCALE, scale) };
        }
    }

    /// Sets subtitle vertical position percentage (e.g. Low=96, Mid=90, High=78).
    pub fn set_sub_pos(&self, pos_percent: i64) {
        let value = cstring(&pos_percent.clamp(0, 100).to_string());
        let inner = self.inner.lock();
        if let Ok(v) = value {
            if unsafe { set_string_async(inner.raw.0, P_SUB_POS, &v) }.is_err() {
                let _ = unsafe { set_string(inner.raw.0, P_SUB_POS, &v) };
            }
        }
    }

    /// Drains pending events and refreshes live properties, returning a state snapshot.
    pub fn poll_state(&self) -> MpvState {
        let mut inner = self.inner.lock();
        let handle = inner.raw.0;

        loop {
            let event_ptr = unsafe { ffi::mpv_wait_event(handle, 0.0) };
            if event_ptr.is_null() {
                break;
            }
            let event = unsafe { &*event_ptr };
            if event.event_id == ffi::MPV_EVENT_NONE {
                break;
            }

            match event.event_id {
                ffi::MPV_EVENT_FILE_LOADED => {
                    inner.state.ready = true;
                    inner.state.eof = false;
                    inner.state.file_loaded_gen = inner.state.file_loaded_gen.wrapping_add(1).max(1);
                    inner.state.error.clear();
                    let (w, h) = unsafe { read_video_dimensions(handle) };
                    if w != 0 && h != 0 {
                        inner.state.video_w = w;
                        inner.state.video_h = h;
                        self.video_w.store(w, Ordering::Relaxed);
                        self.video_h.store(h, Ordering::Relaxed);
                    }
                    crate::diag::info(
                        "mpv",
                        "file loaded",
                        serde_json::json!({"file_loaded_gen": inner.state.file_loaded_gen}),
                    );
                }
                ffi::MPV_EVENT_VIDEO_RECONFIG => {
                    let (w, h) = unsafe { read_video_dimensions(handle) };
                    inner.state.video_w = w;
                    inner.state.video_h = h;
                    self.video_w.store(w, Ordering::Relaxed);
                    self.video_h.store(h, Ordering::Relaxed);
                }
                ffi::MPV_EVENT_START_FILE => {
                    inner.state.ready = false;
                    inner.state.eof = false;
                    inner.state.error.clear();
                    crate::diag::info("mpv", "start file", serde_json::json!({}));
                }
                ffi::MPV_EVENT_END_FILE => {
                    if !event.data.is_null() {
                        let end = unsafe { &*(event.data as *const ffi::MpvEventEndFile) };
                        if end.reason == ffi::MPV_END_FILE_REASON_EOF {
                            inner.state.eof = true;
                        }
                        if end.error != 0 {
                            let msg = mpv_error_string_string(end.error);
                            crate::diag::error(
                                "mpv",
                                "end-file error",
                                serde_json::json!({"reason": end.reason, "code": end.error, "error": msg}),
                            );
                            inner.state.error = msg;
                        }
                    }
                }
                ffi::MPV_EVENT_QUEUE_OVERFLOW => {
                    crate::diag::warn("mpv", "event queue overflow", serde_json::json!({}));
                }
                ffi::MPV_EVENT_SET_PROPERTY_REPLY => {
                    inner.resolve_async_property();
                }
                ffi::MPV_EVENT_COMMAND_REPLY => {
                    if event.error != 0 {
                        let msg = mpv_error_string_string(event.error);
                        if event.reply_userdata == FATAL_CMD_USERDATA {
                            crate::diag::error(
                                "mpv",
                                "fatal command reply error",
                                serde_json::json!({"userdata": event.reply_userdata, "code": event.error, "error": msg}),
                            );
                            inner.state.error = msg;
                        } else {
                            crate::diag::warn(
                                "mpv",
                                "non-fatal command reply error",
                                serde_json::json!({"userdata": event.reply_userdata, "code": event.error, "error": msg}),
                            );
                        }
                    }
                }
                ffi::MPV_EVENT_SHUTDOWN => {
                    inner.state.playing = false;
                    inner.state.ready = false;
                }
                _ => {}
            }
        }

        if !inner.is_property_pending(AsyncProp::Paused) {
            if let Some(v) = unsafe { get_flag(handle, P_PAUSE) } {
                inner.state.paused = v;
            }
        }
        if let Some(v) = unsafe { get_flag(handle, P_PAUSED_FOR_CACHE) } {
            inner.state.buffering = v;
        }
        if let Some(v) = unsafe { get_double(handle, P_TIME_POS) } {
            inner.state.position_sec = v;
        }
        if let Some(v) = unsafe { get_double(handle, P_DURATION) } {
            inner.state.duration_sec = v;
        }
        if !inner.is_property_pending(AsyncProp::Volume) {
            if let Some(v) = unsafe { get_double(handle, P_VOLUME) } {
                inner.state.volume = v;
            }
        }
        if !inner.is_property_pending(AsyncProp::Muted) {
            if let Some(v) = unsafe { get_flag(handle, P_MUTE) } {
                inner.state.muted = v;
            }
        }
        if !inner.is_property_pending(AsyncProp::Speed) {
            if let Some(v) = unsafe { get_double(handle, P_SPEED) } {
                inner.state.speed = v;
            }
        }
        if let Some(v) = unsafe { get_i64(handle, P_WIDTH) } {
            inner.state.video_w = v.max(0) as u32;
        }
        if let Some(v) = unsafe { get_i64(handle, P_HEIGHT) } {
            inner.state.video_h = v.max(0) as u32;
        }
        self.video_w.store(inner.state.video_w, Ordering::Relaxed);
        self.video_h.store(inner.state.video_h, Ordering::Relaxed);
        if let Some(v) = unsafe { get_flag(handle, P_EOF_REACHED) } {
            inner.state.eof = v;
        }

        let idle_active = unsafe { get_flag(handle, P_IDLE_ACTIVE) }.unwrap_or(true);
        if idle_active {
            inner.state.ready = false;
        }
        inner.state.playing = !idle_active && !inner.state.paused && !inner.state.eof;

        inner.state.clone()
    }

    fn video_dimensions(&self) -> (u32, u32) {
        let inner = self.inner.lock();
        unsafe { read_video_dimensions(inner.raw.0) }
    }
}

#[derive(Clone, Copy)]
struct SendWindowPtr(*const slint::Window);

// SAFETY: the pointer is only dereferenced on the Slint event-loop/render
// thread, guarded by `window_alive` and the renderer teardown lifecycle.
unsafe impl Send for SendWindowPtr {}
unsafe impl Sync for SendWindowPtr {}

impl SendWindowPtr {
    unsafe fn request_redraw(self) {
        unsafe {
            (&*self.0).request_redraw();
        }
    }
}

struct AliveGuard(Arc<AtomicBool>);

impl Drop for AliveGuard {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

struct UpdateCtx {
    needs_render: Arc<AtomicBool>,
    wake_pending: Arc<AtomicBool>,
    window_alive: Arc<AtomicBool>,
    window_ptr: SendWindowPtr,
}

unsafe extern "C" fn mpv_update_callback(ctx: *mut c_void) {
    if ctx.is_null() {
        return;
    }
    let update = unsafe { &*(ctx as *const UpdateCtx) };

    update.needs_render.store(true, Ordering::Release);
    if update.wake_pending.swap(true, Ordering::AcqRel) {
        return;
    }

    let needs_render = update.needs_render.clone();
    let wake_pending = update.wake_pending.clone();
    let window_alive = update.window_alive.clone();
    let window_ptr = update.window_ptr;

    let result = slint::invoke_from_event_loop(move || {
        wake_pending.store(false, Ordering::Release);
        if !window_alive.load(Ordering::Acquire) {
            return;
        }
        if !needs_render.load(Ordering::Acquire) {
            return;
        }
        // SAFETY: guarded by `window_alive`; the event loop is the window's thread.
        unsafe {
            window_ptr.request_redraw();
        }
    });

    if result.is_err() {
        update.wake_pending.store(false, Ordering::Release);
    }
}

struct LoaderCtx {
    /// Non-null only during `mpv_render_context_create`, pointing at a local
    /// `&dyn Fn(&CStr) -> *const c_void` provided by Slint.
    dynamic: AtomicPtr<c_void>,
}

type ProcFn = dyn for<'a> Fn(&'a CStr) -> *const c_void + 'static;

unsafe extern "C" fn mpv_get_proc_address_trampoline(
    ctx: *mut c_void,
    name: *const c_char,
) -> *mut c_void {
    if name.is_null() {
        return ptr::null_mut();
    }

    let c_name = unsafe { CStr::from_ptr(name) };

    if !ctx.is_null() {
        let loader = unsafe { &*(ctx as *const LoaderCtx) };
        let dynamic_ptr = loader.dynamic.load(Ordering::Acquire);
        if !dynamic_ptr.is_null() {
            // SAFETY: `dynamic_ptr` points to a `&dyn Fn` local that is alive
            // for the duration of the synchronous `mpv_render_context_create`.
            let get_proc = unsafe { &*(dynamic_ptr as *const &ProcFn) };
            return get_proc(c_name) as *mut c_void;
        }
    }

    // Fallback for any lookup libmpv performs after context creation.
    native_get_proc_address(c_name)
}

#[cfg(target_os = "linux")]
fn native_get_proc_address(name: &CStr) -> *mut c_void {
    use std::ffi::c_int;

    #[link(name = "dl")]
    unsafe extern "C" {
        fn dlsym(handle: *mut c_void, symbol: *const c_char) -> *mut c_void;
        fn dlopen(filename: *const c_char, flag: c_int) -> *mut c_void;
    }

    const RTLD_LAZY: c_int = 1;
    const RTLD_GLOBAL: c_int = 0x100;

    unsafe {
        let direct = dlsym(ptr::null_mut(), name.as_ptr());
        if !direct.is_null() {
            return direct;
        }

        let try_resolver = |handle: *mut c_void| -> *mut c_void {
            for resolver_name in [
                c"eglGetProcAddress",
                c"glXGetProcAddressARB",
                c"glXGetProcAddress",
            ] {
                let resolver = dlsym(handle, resolver_name.as_ptr());
                if resolver.is_null() {
                    continue;
                }
                let resolve: unsafe extern "C" fn(*const c_char) -> *mut c_void =
                    std::mem::transmute(resolver);
                let proc = resolve(name.as_ptr());
                if !proc.is_null() {
                    return proc;
                }
            }
            ptr::null_mut()
        };

        let proc = try_resolver(ptr::null_mut());
        if !proc.is_null() {
            return proc;
        }

        for library in [c"libEGL.so.1", c"libGL.so.1"] {
            let handle = dlopen(library.as_ptr(), RTLD_LAZY | RTLD_GLOBAL);
            if handle.is_null() {
                continue;
            }
            let proc = try_resolver(handle);
            if !proc.is_null() {
                return proc;
            }
        }
    }

    ptr::null_mut()
}

#[cfg(not(target_os = "linux"))]
fn native_get_proc_address(_name: &CStr) -> *mut c_void {
    ptr::null_mut()
}

fn nz(raw: i32) -> Option<NonZeroU32> {
    u32::try_from(raw).ok().and_then(NonZeroU32::new)
}

/// Saves and restores the OpenGL state Slint's renderer relies on while libmpv
/// (and our FBO setup) touches the context. Restores on drop, including errors.
struct GlStateGuard<'a> {
    gl: &'a glow::Context,
    draw_fbo: Option<glow::Framebuffer>,
    read_fbo: Option<glow::Framebuffer>,
    active_texture: u32,
    texture_binding_units: [u32; 5],
    texture_bindings: [Option<glow::Texture>; 5],
    texture_binding_count: usize,
    viewport: [i32; 4],
    scissor_box: [i32; 4],
    clear_color: [f32; 4],
    scissor_test: bool,
    blend: bool,
    depth_test: bool,
    cull_face: bool,
    stencil_test: bool,
    framebuffer_srgb: bool,
    blend_src_rgb: u32,
    blend_dst_rgb: u32,
    blend_src_alpha: u32,
    blend_dst_alpha: u32,
    vertex_array: Option<glow::VertexArray>,
    array_buffer: Option<glow::Buffer>,
    element_array_buffer: Option<glow::Buffer>,
    pixel_unpack_buffer: Option<glow::Buffer>,
    program: Option<glow::Program>,
}

impl<'a> GlStateGuard<'a> {
    fn new(gl: &'a glow::Context) -> Self {
        unsafe {
            let active_texture = gl.get_parameter_i32(glow::ACTIVE_TEXTURE) as u32;

            // Save bindings on the active unit (and the first 4 units, which
            // femtovg/mpv typically use). Fixed stack arrays: no heap allocation
            // on the per-frame render path.
            let mut texture_binding_units = [0u32; 5];
            let mut texture_bindings = [None; 5];
            let mut texture_binding_count = 0usize;
            if !(glow::TEXTURE0..glow::TEXTURE0 + 4).contains(&active_texture) {
                let binding =
                    nz(gl.get_parameter_i32(glow::TEXTURE_BINDING_2D)).map(glow::NativeTexture);
                texture_binding_units[texture_binding_count] = active_texture;
                texture_bindings[texture_binding_count] = binding;
                texture_binding_count += 1;
            }
            for offset in 0..4 {
                let unit = glow::TEXTURE0 + offset;
                gl.active_texture(unit);
                let binding =
                    nz(gl.get_parameter_i32(glow::TEXTURE_BINDING_2D)).map(glow::NativeTexture);
                texture_binding_units[texture_binding_count] = unit;
                texture_bindings[texture_binding_count] = binding;
                texture_binding_count += 1;
            }

            let draw_fbo = nz(gl.get_parameter_i32(glow::DRAW_FRAMEBUFFER_BINDING))
                .map(glow::NativeFramebuffer);
            let read_fbo = nz(gl.get_parameter_i32(glow::READ_FRAMEBUFFER_BINDING))
                .map(glow::NativeFramebuffer);

            let mut viewport = [0; 4];
            gl.get_parameter_i32_slice(glow::VIEWPORT, &mut viewport);
            let mut scissor_box = [0; 4];
            gl.get_parameter_i32_slice(glow::SCISSOR_BOX, &mut scissor_box);
            let mut clear_color = [0.0; 4];
            gl.get_parameter_f32_slice(glow::COLOR_CLEAR_VALUE, &mut clear_color);

            let scissor_test = gl.is_enabled(glow::SCISSOR_TEST);
            let blend = gl.is_enabled(glow::BLEND);
            let depth_test = gl.is_enabled(glow::DEPTH_TEST);
            let cull_face = gl.is_enabled(glow::CULL_FACE);
            let stencil_test = gl.is_enabled(glow::STENCIL_TEST);
            let framebuffer_srgb = gl.is_enabled(glow::FRAMEBUFFER_SRGB);

            let blend_src_rgb = gl.get_parameter_i32(glow::BLEND_SRC_RGB) as u32;
            let blend_dst_rgb = gl.get_parameter_i32(glow::BLEND_DST_RGB) as u32;
            let blend_src_alpha = gl.get_parameter_i32(glow::BLEND_SRC_ALPHA) as u32;
            let blend_dst_alpha = gl.get_parameter_i32(glow::BLEND_DST_ALPHA) as u32;

            let vertex_array =
                nz(gl.get_parameter_i32(glow::VERTEX_ARRAY_BINDING)).map(glow::NativeVertexArray);
            let array_buffer =
                nz(gl.get_parameter_i32(glow::ARRAY_BUFFER_BINDING)).map(glow::NativeBuffer);
            let element_array_buffer = nz(gl.get_parameter_i32(glow::ELEMENT_ARRAY_BUFFER_BINDING))
                .map(glow::NativeBuffer);
            let pixel_unpack_buffer =
                nz(gl.get_parameter_i32(glow::PIXEL_UNPACK_BUFFER_BINDING)).map(glow::NativeBuffer);
            let program = nz(gl.get_parameter_i32(glow::CURRENT_PROGRAM)).map(glow::NativeProgram);

            // Put the context into the standard defaults libmpv expects.
            gl.active_texture(glow::TEXTURE0);
            for offset in 0..4 {
                gl.active_texture(glow::TEXTURE0 + offset);
                gl.bind_texture(glow::TEXTURE_2D, None);
            }
            gl.active_texture(glow::TEXTURE0);
            gl.bind_vertex_array(None);
            gl.bind_buffer(glow::ARRAY_BUFFER, None);
            gl.bind_buffer(glow::ELEMENT_ARRAY_BUFFER, None);
            gl.bind_buffer(glow::PIXEL_UNPACK_BUFFER, None);
            gl.use_program(None);
            gl.disable(glow::SCISSOR_TEST);
            gl.disable(glow::BLEND);
            gl.disable(glow::DEPTH_TEST);
            gl.disable(glow::CULL_FACE);
            gl.disable(glow::STENCIL_TEST);
            gl.disable(glow::FRAMEBUFFER_SRGB);

            Self {
                gl,
                draw_fbo,
                read_fbo,
                active_texture,
                texture_binding_units,
                texture_bindings,
                texture_binding_count,
                viewport,
                scissor_box,
                clear_color,
                scissor_test,
                blend,
                depth_test,
                cull_face,
                stencil_test,
                framebuffer_srgb,
                blend_src_rgb,
                blend_dst_rgb,
                blend_src_alpha,
                blend_dst_alpha,
                vertex_array,
                array_buffer,
                element_array_buffer,
                pixel_unpack_buffer,
                program,
            }
        }
    }
}

impl Drop for GlStateGuard<'_> {
    fn drop(&mut self) {
        let gl = self.gl;
        unsafe {
            gl.bind_framebuffer(glow::DRAW_FRAMEBUFFER, self.draw_fbo);
            gl.bind_framebuffer(glow::READ_FRAMEBUFFER, self.read_fbo);

            gl.viewport(
                self.viewport[0],
                self.viewport[1],
                self.viewport[2],
                self.viewport[3],
            );
            gl.scissor(
                self.scissor_box[0],
                self.scissor_box[1],
                self.scissor_box[2],
                self.scissor_box[3],
            );
            gl.clear_color(
                self.clear_color[0],
                self.clear_color[1],
                self.clear_color[2],
                self.clear_color[3],
            );

            if self.scissor_test {
                gl.enable(glow::SCISSOR_TEST);
            } else {
                gl.disable(glow::SCISSOR_TEST);
            }
            if self.blend {
                gl.enable(glow::BLEND);
            } else {
                gl.disable(glow::BLEND);
            }
            if self.depth_test {
                gl.enable(glow::DEPTH_TEST);
            } else {
                gl.disable(glow::DEPTH_TEST);
            }
            if self.cull_face {
                gl.enable(glow::CULL_FACE);
            } else {
                gl.disable(glow::CULL_FACE);
            }
            if self.stencil_test {
                gl.enable(glow::STENCIL_TEST);
            } else {
                gl.disable(glow::STENCIL_TEST);
            }
            if self.framebuffer_srgb {
                gl.enable(glow::FRAMEBUFFER_SRGB);
            } else {
                gl.disable(glow::FRAMEBUFFER_SRGB);
            }

            gl.blend_func_separate(
                self.blend_src_rgb,
                self.blend_dst_rgb,
                self.blend_src_alpha,
                self.blend_dst_alpha,
            );

            gl.bind_vertex_array(self.vertex_array);
            gl.bind_buffer(glow::ARRAY_BUFFER, self.array_buffer);
            gl.bind_buffer(glow::ELEMENT_ARRAY_BUFFER, self.element_array_buffer);
            gl.bind_buffer(glow::PIXEL_UNPACK_BUFFER, self.pixel_unpack_buffer);
            gl.use_program(self.program);

            for index in 0..self.texture_binding_count {
                gl.active_texture(self.texture_binding_units[index]);
                gl.bind_texture(glow::TEXTURE_2D, self.texture_bindings[index]);
            }
            gl.active_texture(self.active_texture);
        }
    }
}

struct MpvGlRenderer {
    gl: glow::Context,
    mpv_ctx: *mut ffi::MpvRenderContext,
    _loader_ctx: Box<LoaderCtx>,
    _update_ctx: Box<UpdateCtx>,
    texture: Option<glow::Texture>,
    fbo: Option<glow::Framebuffer>,
    texture_w: u32,
    texture_h: u32,
    last_bound_frame: Option<(NonZeroU32, u32, u32)>,
}

impl MpvGlRenderer {
    fn new(
        player: &MpvPlayer,
        get_proc_address: &dyn Fn(&CStr) -> *const c_void,
        needs_render: Arc<AtomicBool>,
        wake_pending: Arc<AtomicBool>,
        window_alive: Arc<AtomicBool>,
        window_ptr: SendWindowPtr,
    ) -> Result<Self, String> {
        let gl = unsafe { glow::Context::from_loader_function_cstr(|name| get_proc_address(name)) };

        let mut loader_ctx = Box::new(LoaderCtx {
            dynamic: AtomicPtr::new(ptr::null_mut()),
        });

        // Keep a `&dyn Fn` local alive during context creation; libmpv only
        // needs the Slint loader synchronously here. Later lookups use the
        // native fallback in the trampoline.
        let get_proc_ref = get_proc_address;
        let dynamic_ptr = &get_proc_ref as *const _ as *mut c_void;
        loader_ctx.dynamic.store(dynamic_ptr, Ordering::Release);

        let mut update_ctx = Box::new(UpdateCtx {
            needs_render,
            wake_pending,
            window_alive,
            window_ptr,
        });
        let update_ctx_ptr = (&mut *update_ctx as *mut UpdateCtx).cast::<c_void>();

        let mut init_params = ffi::MpvOpenGLInitParams {
            get_proc_address: Some(mpv_get_proc_address_trampoline),
            get_proc_address_ctx: (&mut *loader_ctx as *mut LoaderCtx).cast::<c_void>(),
        };

        let mut params = [
            ffi::MpvRenderParam {
                type_: ffi::MPV_RENDER_PARAM_API_TYPE,
                data: ffi::MPV_RENDER_API_TYPE_OPENGL.as_ptr() as *mut c_void,
            },
            ffi::MpvRenderParam {
                type_: ffi::MPV_RENDER_PARAM_OPENGL_INIT_PARAMS,
                data: (&mut init_params as *mut ffi::MpvOpenGLInitParams).cast::<c_void>(),
            },
            ffi::MpvRenderParam {
                type_: ffi::MPV_RENDER_PARAM_INVALID,
                data: ptr::null_mut(),
            },
        ];

        let mut mpv_ctx: *mut ffi::MpvRenderContext = ptr::null_mut();
        let create_code = unsafe {
            ffi::mpv_render_context_create(&mut mpv_ctx, player.raw_handle(), params.as_mut_ptr())
        };

        // Clear the ephemeral Slint loader reference immediately.
        loader_ctx.dynamic.store(ptr::null_mut(), Ordering::Release);

        if create_code < 0 {
            return Err(format!(
                "mpv_render_context_create failed: {}",
                mpv_error_string_string(create_code)
            ));
        }

        let renderer = Self {
            gl,
            mpv_ctx,
            _loader_ctx: loader_ctx,
            _update_ctx: update_ctx,
            texture: None,
            fbo: None,
            texture_w: 0,
            texture_h: 0,
            last_bound_frame: None,
        };

        unsafe {
            ffi::mpv_render_context_set_update_callback(
                mpv_ctx,
                Some(mpv_update_callback),
                update_ctx_ptr,
            );
        }

        Ok(renderer)
    }

    unsafe fn destroy(&mut self) {
        if !self.mpv_ctx.is_null() {
            let ctx = self.mpv_ctx;
            self.mpv_ctx = ptr::null_mut();
            unsafe {
                ffi::mpv_render_context_free(ctx);
            }
        }
        if let Some(fbo) = self.fbo.take() {
            unsafe {
                self.gl.delete_framebuffer(fbo);
            }
        }
        if let Some(texture) = self.texture.take() {
            unsafe {
                self.gl.delete_texture(texture);
            }
        }
        self.texture_w = 0;
        self.texture_h = 0;
    }

    fn ensure_target(
        gl: &glow::Context,
        texture: &mut Option<glow::Texture>,
        fbo: &mut Option<glow::Framebuffer>,
        texture_w: &mut u32,
        texture_h: &mut u32,
        width: u32,
        height: u32,
    ) -> Result<bool, String> {
        if *texture_w == width && *texture_h == height && texture.is_some() && fbo.is_some() {
            return Ok(false);
        }

        unsafe {
            let new_texture = gl.create_texture()?;
            gl.bind_texture(glow::TEXTURE_2D, Some(new_texture));
            gl.tex_image_2d(
                glow::TEXTURE_2D,
                0,
                glow::RGBA8 as i32,
                width as i32,
                height as i32,
                0,
                glow::RGBA,
                glow::UNSIGNED_BYTE,
                glow::PixelUnpackData::Slice(None),
            );
            gl.tex_parameter_i32(
                glow::TEXTURE_2D,
                glow::TEXTURE_MIN_FILTER,
                glow::LINEAR as i32,
            );
            gl.tex_parameter_i32(
                glow::TEXTURE_2D,
                glow::TEXTURE_MAG_FILTER,
                glow::LINEAR as i32,
            );
            gl.tex_parameter_i32(
                glow::TEXTURE_2D,
                glow::TEXTURE_WRAP_S,
                glow::CLAMP_TO_EDGE as i32,
            );
            gl.tex_parameter_i32(
                glow::TEXTURE_2D,
                glow::TEXTURE_WRAP_T,
                glow::CLAMP_TO_EDGE as i32,
            );

            let new_fbo = match gl.create_framebuffer() {
                Ok(fbo) => fbo,
                Err(err) => {
                    gl.bind_texture(glow::TEXTURE_2D, None);
                    gl.delete_texture(new_texture);
                    return Err(err);
                }
            };

            gl.bind_framebuffer(glow::FRAMEBUFFER, Some(new_fbo));
            gl.framebuffer_texture_2d(
                glow::FRAMEBUFFER,
                glow::COLOR_ATTACHMENT0,
                glow::TEXTURE_2D,
                Some(new_texture),
                0,
            );

            let status = gl.check_framebuffer_status(glow::FRAMEBUFFER);
            if status != glow::FRAMEBUFFER_COMPLETE {
                gl.bind_framebuffer(glow::FRAMEBUFFER, None);
                gl.delete_framebuffer(new_fbo);
                gl.bind_texture(glow::TEXTURE_2D, None);
                gl.delete_texture(new_texture);
                return Err(format!(
                    "OpenGL framebuffer incomplete (status 0x{status:x})"
                ));
            }

            let old_texture = std::mem::replace(texture, Some(new_texture));
            let old_fbo = std::mem::replace(fbo, Some(new_fbo));
            if let Some(old_fbo) = old_fbo {
                gl.delete_framebuffer(old_fbo);
            }
            if let Some(old_texture) = old_texture {
                gl.delete_texture(old_texture);
            }
            *texture_w = width;
            *texture_h = height;
        }

        Ok(true)
    }

    fn render(&mut self, width: u32, height: u32) -> Result<(NonZeroU32, u32, u32), String> {
        let MpvGlRenderer {
            gl,
            mpv_ctx,
            texture,
            fbo,
            texture_w,
            texture_h,
            last_bound_frame,
            ..
        } = self;
        let gl: &glow::Context = &*gl;

        let guard = GlStateGuard::new(gl);
        let result = (|| -> Result<(NonZeroU32, u32, u32), String> {
            if Self::ensure_target(gl, texture, fbo, texture_w, texture_h, width, height)? {
                *last_bound_frame = None;
            }

            let fbo_id = (*fbo).ok_or_else(|| "missing OpenGL FBO".to_string())?;
            let texture_id = (*texture).ok_or_else(|| "missing OpenGL texture".to_string())?;
            let mpv_ctx = *mpv_ctx;
            if mpv_ctx.is_null() {
                return Err("mpv render context is not initialized".to_string());
            }

            let mut fbo_desc = ffi::MpvOpenGLFbo {
                fbo: fbo_id.0.get() as c_int,
                w: width as c_int,
                h: height as c_int,
                internal_format: glow::RGBA8 as c_int,
            };
            // mpv's normal FBO rendering (FLIP_Y=0) places the top of the
            // video at texture v=0, matching Slint's TopLeft origin.
            let mut flip_y: c_int = 0;
            // Never block Slint's render thread waiting for mpv's target frame time.
            let mut block_for_target_time: c_int = 0;

            let mut params = [
                ffi::MpvRenderParam {
                    type_: ffi::MPV_RENDER_PARAM_OPENGL_FBO,
                    data: (&mut fbo_desc as *mut ffi::MpvOpenGLFbo).cast::<c_void>(),
                },
                ffi::MpvRenderParam {
                    type_: ffi::MPV_RENDER_PARAM_FLIP_Y,
                    data: (&mut flip_y as *mut c_int).cast::<c_void>(),
                },
                ffi::MpvRenderParam {
                    type_: ffi::MPV_RENDER_PARAM_BLOCK_FOR_TARGET_TIME,
                    data: (&mut block_for_target_time as *mut c_int).cast::<c_void>(),
                },
                ffi::MpvRenderParam {
                    type_: ffi::MPV_RENDER_PARAM_INVALID,
                    data: ptr::null_mut(),
                },
            ];

            let code = unsafe {
                gl.bind_framebuffer(glow::FRAMEBUFFER, Some(fbo_id));
                gl.viewport(0, 0, width as i32, height as i32);
                ffi::mpv_render_context_render(mpv_ctx, params.as_mut_ptr())
            };
            if code < 0 {
                return Err(format!(
                    "mpv_render_context_render failed: {}",
                    mpv_error_string_string(code)
                ));
            }

            Ok((texture_id.0, width, height))
        })();
        drop(guard);
        result
    }
}

impl Drop for MpvGlRenderer {
    fn drop(&mut self) {
        if !self.mpv_ctx.is_null() || self.fbo.is_some() || self.texture.is_some() {
            unsafe {
                self.destroy();
            }
        }
    }
}

const MAX_FBO_WIDTH: u32 = 3840;
const MAX_FBO_HEIGHT: u32 = 2160;

fn fit_fbo_dimensions(video_w: u32, video_h: u32) -> (u32, u32) {
    let video_w = video_w.max(1);
    let video_h = video_h.max(1);
    if video_w <= MAX_FBO_WIDTH && video_h <= MAX_FBO_HEIGHT {
        return (video_w, video_h);
    }

    let scale = (MAX_FBO_WIDTH as f64 / video_w as f64).min(MAX_FBO_HEIGHT as f64 / video_h as f64);
    let width = ((video_w as f64 * scale).floor() as u32).clamp(1, MAX_FBO_WIDTH);
    let height = ((video_h as f64 * scale).floor() as u32).clamp(1, MAX_FBO_HEIGHT);
    (width, height)
}

/// Attaches a zero-copy libmpv OpenGL renderer to a Slint window.
///
/// `on_frame` is invoked on Slint's rendering thread with a borrowed OpenGL
/// texture image pointing at the FBO texture rendered by libmpv.
pub fn attach_slint_renderer<F>(
    player: Arc<MpvPlayer>,
    window: &slint::Window,
    on_frame: F,
) -> Result<(), slint::SetRenderingNotifierError>
where
    F: Fn(slint::Image) + 'static,
{
    let needs_render = Arc::new(AtomicBool::new(false));
    let wake_pending = Arc::new(AtomicBool::new(false));
    let window_alive = Arc::new(AtomicBool::new(true));
    let window_ptr = SendWindowPtr(window as *const slint::Window);
    let alive_guard = AliveGuard(window_alive.clone());

    let mut renderer: Option<MpvGlRenderer> = None;

    window.set_rendering_notifier(move |state, graphics_api| {
        // Keeps `alive_guard` owned by the notifier closure so that dropping
        // the renderer disarms any queued wake-ups.
        let _guard = &alive_guard;

        match state {
            slint::RenderingState::RenderingSetup => {
                if renderer.is_some() {
                    return;
                }
                let slint::GraphicsAPI::NativeOpenGL { get_proc_address } = graphics_api else {
                    player.set_error_internal(
                        "Slint rendering backend is not OpenGL; zero-copy video requires NativeOpenGL",
                    );
                    return;
                };

                window_alive.store(true, Ordering::SeqCst);
                match MpvGlRenderer::new(
                    &player,
                    *get_proc_address,
                    needs_render.clone(),
                    wake_pending.clone(),
                    window_alive.clone(),
                    window_ptr,
                ) {
                    Ok(new_renderer) => {
                        renderer = Some(new_renderer);
                    }
                    Err(err) => {
                        player.set_error_internal(err);
                    }
                }
            }
            slint::RenderingState::BeforeRendering => {
                let Some(active_renderer) = renderer.as_mut() else {
                    return;
                };
                if active_renderer.mpv_ctx.is_null() {
                    return;
                }

                // Release the video FBO/texture promptly after stop() to free VRAM/driver RAM.
                if player.release_surface.swap(false, Ordering::AcqRel) {
                    active_renderer.last_bound_frame = None;
                    on_frame(slint::Image::default());
                    if let Some(fbo) = active_renderer.fbo.take() {
                        unsafe { active_renderer.gl.delete_framebuffer(fbo) };
                    }
                    if let Some(tex) = active_renderer.texture.take() {
                        unsafe { active_renderer.gl.delete_texture(tex) };
                    }
                    active_renderer.texture_w = 0;
                    active_renderer.texture_h = 0;
                    return;
                }

                // Coalesce wakeups; only an actual new mpv frame triggers a render.
                let _ = needs_render.swap(false, Ordering::AcqRel);
                let update_flags =
                    unsafe { ffi::mpv_render_context_update(active_renderer.mpv_ctx) };
                if (update_flags & ffi::MPV_RENDER_UPDATE_FRAME) == 0 {
                    return;
                }

                let mut video_w = player.video_w.load(Ordering::Relaxed);
                let mut video_h = player.video_h.load(Ordering::Relaxed);
                if video_w == 0 || video_h == 0 {
                    let (w, h) = player.video_dimensions();
                    video_w = w;
                    video_h = h;
                    if w != 0 && h != 0 {
                        player.video_w.store(w, Ordering::Relaxed);
                        player.video_h.store(h, Ordering::Relaxed);
                    }
                }
                if video_w == 0 || video_h == 0 {
                    return;
                }
                let (target_w, target_h) = fit_fbo_dimensions(video_w, video_h);

                match active_renderer.render(target_w, target_h) {
                    Ok((texture_id, width, height)) => {
                        // FemtoVG binds the texture live on every redraw. Only
                        // mutate the frame image when the texture identity or
                        // dimensions actually change, to avoid a second full
                        // render pass and texture-cache churn per frame.
                        if active_renderer.last_bound_frame != Some((texture_id, width, height)) {
                            // Slint's IntSize is euclid's Size2D<u32>. It is not
                            // re-exported at the slint crate root, so pull it from
                            // the public re-export module used by generated code.
                            let size = slint::private_unstable_api::re_exports::IntSize::new(
                                width, height,
                            );
                            let image = unsafe {
                                slint::BorrowedOpenGLTextureBuilder::new_gl_2d_rgba_texture(
                                    texture_id, size,
                                )
                                .origin(slint::BorrowedOpenGLTextureOrigin::TopLeft)
                                .build()
                            };
                            on_frame(image);
                            active_renderer.last_bound_frame = Some((texture_id, width, height));
                        }
                    }
                    Err(err) => {
                        player.set_error_internal(err);
                    }
                }
            }
            slint::RenderingState::RenderingTeardown => {
                window_alive.store(false, Ordering::SeqCst);
                if let Some(mut active_renderer) = renderer.take() {
                    unsafe {
                        active_renderer.destroy();
                    }
                }
            }
            _ => {}
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ffi_abi_sizes_and_constants() {
        assert_eq!(std::mem::size_of::<ffi::MpvRenderParam>(), 16);
        assert_eq!(std::mem::size_of::<ffi::MpvOpenGLInitParams>(), 16);
        assert_eq!(std::mem::size_of::<ffi::MpvOpenGLFbo>(), 16);
        assert_eq!(std::mem::size_of::<ffi::MpvEvent>(), 24);
        assert_eq!(std::mem::size_of::<ffi::MpvEventEndFile>(), 32);

        assert_eq!(ffi::MPV_FORMAT_NONE, 0);
        assert_eq!(ffi::MPV_FORMAT_STRING, 1);
        assert_eq!(ffi::MPV_FORMAT_OSD_STRING, 2);
        assert_eq!(ffi::MPV_FORMAT_FLAG, 3);
        assert_eq!(ffi::MPV_FORMAT_INT64, 4);
        assert_eq!(ffi::MPV_FORMAT_DOUBLE, 5);

        assert_eq!(ffi::MPV_RENDER_PARAM_INVALID, 0);
        assert_eq!(ffi::MPV_RENDER_PARAM_API_TYPE, 1);
        assert_eq!(ffi::MPV_RENDER_PARAM_OPENGL_INIT_PARAMS, 2);
        assert_eq!(ffi::MPV_RENDER_PARAM_OPENGL_FBO, 3);
        assert_eq!(ffi::MPV_RENDER_PARAM_FLIP_Y, 4);
        assert_eq!(ffi::MPV_RENDER_UPDATE_FRAME, 1);

        assert_eq!(ffi::MPV_EVENT_FILE_LOADED, 8);
        assert_eq!(ffi::MPV_EVENT_END_FILE, 7);
        assert_eq!(ffi::MPV_EVENT_START_FILE, 6);
    }

    #[test]
    fn player_creation_and_property_roundtrip() {
        let player = MpvPlayer::new(false).expect("create libmpv player");

        player.set_volume(42.0);
        player.set_muted(true);
        player.set_speed(1.5);
        player.set_paused(true);

        let state = player.poll_state();
        assert!(
            (state.volume - 42.0).abs() < 0.01,
            "volume={}",
            state.volume
        );
        assert!(state.muted);
        assert!((state.speed - 1.5).abs() < 0.01, "speed={}", state.speed);
        assert!(state.paused);
        assert!(state.error.is_empty(), "unexpected error: {}", state.error);

        player.set_muted(false);
        player.set_paused(false);
        player.set_speed(1.0);
        player.set_volume(100.0);
        player.set_sub_delay(0.25);
        player.set_sub_scale(1.15);
        player.set_sub_pos(90);

        // Regression test: sub-remove returns MPV_ERROR_COMMAND when no external
        // subtitle track exists; that async reply must never poison fatal state.error.
        player.clear_subtitles();
        std::thread::sleep(std::time::Duration::from_millis(50));
        let state_after_clear = player.poll_state();
        assert!(
            state_after_clear.error.is_empty(),
            "clear_subtitles should not set fatal error, got: {}",
            state_after_clear.error
        );
    }
}
