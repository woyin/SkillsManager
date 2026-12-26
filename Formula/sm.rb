# Homebrew formula for sm (SkillsManager).
#
# 此文件由 .github/workflows/release.yml 在每次发布时自动重新生成
# (version、各 url、各 sha256 会被覆盖)。请勿手动修改这些字段;
# 如需调整 install/test 逻辑,改 .github/scripts/sync_formula.py 中的模板。
class Sm < Formula
  desc "SkillsManager — manage AI agent skills and MCP configurations"
  homepage "https://github.com/woyin/SkillsManager"
  license "MIT"
  version "0.6.2"

  on_macos do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.2/sm_v0.6.2_darwin_arm64.tar.gz"
      sha256 "4d93c9afe9ddfdfb38ef6435cbef37aea4617cb2e41bc16a53aa2f3965933cc0"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.2/sm_v0.6.2_darwin_amd64.tar.gz"
      sha256 "b4b78ebc146366a3252a5df35638a19f9913c45a194291bfb96b10a9065c0024"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.2/sm_v0.6.2_linux_arm64.tar.gz"
      sha256 "ec87af235c4f55b636b5acc3450729900fca0db1468eb3db0b402c04f7a0a3cc"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.6.2/sm_v0.6.2_linux_amd64.tar.gz"
      sha256 "b2207e212cf0993d670c79e575a1f5eae50022f05a35f2f882945e7b46d59582"
    end
  end

  def install
    bin.install "sm"
    generate_completions_from_executable(bin/"sm", "completion")
  end

  test do
    assert_match "0.6.2", shell_output("#{bin}/sm --version")
  end
end
