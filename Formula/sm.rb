# Homebrew formula for sm (SkillsManager).
#
# 此文件由 .github/workflows/release.yml 在每次发布时自动重新生成
# (version、各 url、各 sha256 会被覆盖)。请勿手动修改这些字段;
# 如需调整 install/test 逻辑,改 .github/scripts/sync_formula.py 中的模板。
class Sm < Formula
  desc "SkillsManager — manage AI agent skills and MCP configurations"
  homepage "https://github.com/woyin/SkillsManager"
  license "MIT"
  version "0.6.3"

  on_macos do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.3/sm_v0.6.3_darwin_arm64.tar.gz"
      sha256 "1e01158bebef58975b6760f8866cbc2a204d7ed6363267e81df7b2c3ff778dc6"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.3/sm_v0.6.3_darwin_amd64.tar.gz"
      sha256 "33a5077cfa97393950c1afc21b376591889a260eb16bd7327d51aaf7761a00ec"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.3/sm_v0.6.3_linux_arm64.tar.gz"
      sha256 "f7765e10e1832af3934e6c6bfce355123c89c1321c26fb77a273ef388b745ab6"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.3/sm_v0.6.3_linux_amd64.tar.gz"
      sha256 "a29aa4baa023399bee01118c0a5eda50cf37ba36f3e81e1f4f4829ae923fb2a6"
    end
  end

  def install
    bin.install "sm"
    generate_completions_from_executable(bin/"sm", "completion")
  end

  test do
    assert_match "0.6.3", shell_output("#{bin}/sm --version")
  end
end
