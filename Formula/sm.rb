# Homebrew formula for sm (SkillsManager).
#
# 此文件由 .github/workflows/release.yml 在每次发布时自动重新生成
# (version、各 url、各 sha256 会被覆盖)。请勿手动修改这些字段;
# 如需调整 install/test 逻辑,改 .github/scripts/sync_formula.py 中的模板。
class Sm < Formula
  desc "SkillsManager — manage AI agent skills and MCP configurations"
  homepage "https://github.com/woyin/SkillsManager"
  license "MIT"
  version "0.6.0"

  on_macos do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.0/sm_v0.6.0_darwin_arm64.tar.gz"
      sha256 "e291e8e57375e7498bea2a3074e25cc69c82a2d40bbc5f50df6ea17133f89429"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.0/sm_v0.6.0_darwin_amd64.tar.gz"
      sha256 "c307b8a14d2e0903defc4665a73d4818ea7db48edf841c1fe5b10900571e54a7"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.0/sm_v0.6.0_linux_arm64.tar.gz"
      sha256 "55871d46c4fc7b12ea01c92e93116d58b99700680092cdb6a468d00342a192b9"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.0/sm_v0.6.0_linux_amd64.tar.gz"
      sha256 "057f676e9c279ecf13b0aab8ecabbca7f7114832cd0ec0a36857cb257a1ed4b4"
    end
  end

  def install
    bin.install "sm"
    generate_completions_from_executable(bin/"sm", "completion")
  end

  test do
    assert_match "0.6.0", shell_output("#{bin}/sm --version")
  end
end
