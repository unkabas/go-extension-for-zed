use zed_extension_api as zed;

const REPOSITORY: &str = "https://github.com/unkabas/go-extension-for-zed";

struct GoPackageOnOpen;

fn download_server(language_server_id: &zed::LanguageServerId) -> zed::Result<String> {
    let (os, arch) = zed::current_platform();
    let os = match os {
        zed::Os::Mac => "darwin",
        zed::Os::Linux => "linux",
        _ => return Err("Install zed-go manually for this operating system".into()),
    };
    let arch = match arch {
        zed::Architecture::Aarch64 => "arm64",
        zed::Architecture::X8664 => "amd64",
        _ => return Err("Install zed-go manually for this architecture".into()),
    };
    let version = env!("CARGO_PKG_VERSION");
    let directory = format!("zed-go-{version}-{os}-{arch}");
    let binary = format!("{directory}/zed-go");
    if std::fs::metadata(&binary).is_ok_and(|info| info.is_file()) {
        return Ok(binary);
    }

    let asset = format!("go-extension-for-zed-{os}-{arch}.tar.gz");
    let url = format!("{REPOSITORY}/releases/download/v{version}/{asset}");
    let staging = format!("{directory}.partial");
    let _ = std::fs::remove_dir_all(&staging);
    zed::set_language_server_installation_status(
        language_server_id,
        &zed::LanguageServerInstallationStatus::Downloading,
    );
    let result: zed::Result<String> = (|| {
        zed::download_file(&url, &staging, zed::DownloadedFileType::GzipTar)?;
        zed::make_file_executable(&format!("{staging}/zed-go"))?;
        std::fs::rename(&staging, &directory).map_err(|error| error.to_string())?;
        Ok(binary)
    })();
    let status = match &result {
        Ok(_) => zed::LanguageServerInstallationStatus::None,
        Err(error) => {
            let _ = std::fs::remove_dir_all(staging);
            zed::LanguageServerInstallationStatus::Failed(error.clone())
        }
    };
    zed::set_language_server_installation_status(language_server_id, &status);
    result
}

impl zed::Extension for GoPackageOnOpen {
    fn new() -> Self {
        Self
    }

    fn language_server_command(
        &mut self,
        language_server_id: &zed::LanguageServerId,
        worktree: &zed::Worktree,
    ) -> zed::Result<zed::Command> {
        let settings = zed::settings::LspSettings::for_worktree(language_server_id.as_ref(), worktree)?;
        let command = match settings.binary.and_then(|binary| binary.path).or_else(|| worktree.which("zed-go")) {
            Some(command) => command,
            None => download_server(language_server_id)?,
        };

        Ok(zed::Command {
            command,
            args: vec!["lsp".to_string()],
            env: Default::default(),
        })
    }
}

zed::register_extension!(GoPackageOnOpen);
