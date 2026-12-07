use zed_extension_api as zed;

struct GoPackageOnOpen;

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
        let command = settings
            .binary
            .and_then(|binary| binary.path)
            .or_else(|| worktree.which("zed-go"))
            .ok_or_else(|| "The Go Package on Open installer must configure the zed-go binary".to_string())?;

        Ok(zed::Command {
            command,
            args: vec!["lsp".to_string()],
            env: Default::default(),
        })
    }
}

zed::register_extension!(GoPackageOnOpen);
