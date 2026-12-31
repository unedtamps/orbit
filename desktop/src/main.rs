mod api;
mod config;
mod controller;
mod diag;
mod mpv;
mod sources;
mod streamer;

slint::include_modules!();

#[cfg(all(target_os = "linux", target_env = "gnu"))]
fn configure_allocator() {
    const M_TRIM_THRESHOLD: std::ffi::c_int = -1;
    const M_MMAP_THRESHOLD: std::ffi::c_int = -3;
    const M_ARENA_MAX: std::ffi::c_int = -8;
    unsafe extern "C" {
        fn mallopt(param: std::ffi::c_int, value: std::ffi::c_int) -> std::ffi::c_int;
    }
    unsafe {
        let _ = mallopt(M_ARENA_MAX, 2);
        let _ = mallopt(M_MMAP_THRESHOLD, 128 * 1024);
        let _ = mallopt(M_TRIM_THRESHOLD, 128 * 1024);
    }
}

#[cfg(not(all(target_os = "linux", target_env = "gnu")))]
fn configure_allocator() {}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    configure_allocator();

    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(4)
        .max_blocking_threads(24)
        .enable_all()
        .thread_name("orbit-rt")
        .build()?;

    diag::init(rt.handle(), diag::should_enable_from_env_and_args());

    let (_ui, ctrl, _timers) = {
        let _rt_guard = rt.enter();
        let ui = AppWindow::new()?;
        let ctrl = controller::Controller::init(&ui, rt.handle().clone());
        let timers = ctrl.install_timers();
        ui.run()?;
        (ui, ctrl, timers)
    };
    ctrl.shutdown();
    Ok(())
}
