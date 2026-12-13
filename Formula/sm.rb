# Homebrew formula for sm (SkillsManager).
#
# 此文件由 .github/workflows/release.yml 在每次发布时自动重新生成
# (version、各 url、各 sha256 会被覆盖)。请勿手动修改这些字段;
# 如需调整 install/test 逻辑,改 .github/scripts/sync_formula.py 中的模板。
class Sm < Formula
  desc "SkillsManager — manage AI agent skills and MCP configurations"
  homepage "https://github.com/woyin/SkillsManager"
  license "MIT"
  version "0.5.0"

  on_macos do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.5.0/sm_v0.5.0_darwin_arm64.tar.gz"
      sha256 "84aa525a43fce026aeff8851df341b7f11547b10753cbcd9216d8383d78f8dc0"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.5.0/sm_v0.5.0_darwin_amd64.tar.gz"
      sha256 "c89fc4d781e1a0967fad8de56d7e3cff9f47ec5272e4c27dcfb8a0d1d4b146fc"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.5.0/sm_v0.5.0_linux_arm64.tar.gz"
      sha256 "aff3d8a185a0028f9535e8a8bb6ee99299ed0b095c1f498466cbf562820de999"
    end
    on_intel do
      url "https://github.com/woyin/SkillsManager/releases/download/v0.5.0/sm_v0.5.0_linux_amd64.tar.gz"
      sha256 "240bc2e74d13b70eededc91c0f339d2644fd4b0288a1e662557c43b4d117941d"
    end
  end

  def install
    bin.install "sm"
    generate_completions_from_executable(bin/"sm", "completion")
  end

  test do
    assert_match "0.5.0", shell_output("#{bin}/sm --version")
  end
end
