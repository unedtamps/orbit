fn main() {
    slint_build::compile("ui/app.slint").expect("Slint UI compilation failed");
    #[cfg(target_os = "linux")]
    println!("cargo:rustc-link-lib=mpv");
    #[cfg(target_os = "macos")]
    println!("cargo:rustc-link-lib=mpv");
    #[cfg(target_os = "windows")]
    println!("cargo:rustc-link-lib=libmpv");
}
