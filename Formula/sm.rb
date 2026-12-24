# Homebrew formula for sm (SkillsManager).
#
# 此文件由 .github/workflows/release.yml 在每次发布时自动重新生成
# (version、各 url、各 sha256 会被覆盖)。请勿手动修改这些字段;
# 如需调整 install/test 逻辑,改 .github/scripts/sync_formula.py 中的模板。
class Sm < Formula
  desc "SkillsManager — manage AI agent skills and MCP configurations"
  homepage "https://github.com/woyin/SkillsManager"
  license "MIT"
  version "0.6.1"

  on_macos do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.1/sm_v0.6.1_darwin_arm64.tar.gz"
      sha256 "a95798c85de7b891c414c7cf6eea4c47006134d2c71e6916c375eb51e1abeaba"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.1/sm_v0.6.1_darwin_amd64.tar.gz"
      sha256 "c5555876b3d6e68bb0dcd8d8a021a5eaeb13096dc6656b3441e4adf4e7bfe103"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.1/sm_v0.6.1_linux_arm64.tar.gz"
      sha256 "0c7f1cdaf831c23f4e81c26f449d71bd8fad2053af42d3e0c86154fa677a52f9"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.1/sm_v0.6.1_linux_amd64.tar.gz"
      sha256 "684b5f861c5366875dc07bf91f10e3ff6f4343a4a56f241824ae599aee65e3a4"
    end
  end

  def install
    bin.install "sm"
    generate_completions_from_executable(bin/"sm", "completion")
  end

  test do
    assert_match "0.6.1", shell_output("#{bin}/sm --version")
  end
end
