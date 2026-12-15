#pragma once

#include <QProcess>
#include <QString>
#include <QTemporaryDir>

// Hermetic real-core fixture for the Layer-C suites (U5, docs/roadmap.md
// §12.6): the test owns the exact kikimora-core process, a fake Toad helper
// and a temp filesystem root carrying every mutable runtime path, so the
// suites never touch product /etc, /var/lib, /run or ProgramData state and
// never depend on an operator-installed core.
namespace UiTest {

class LiveCoreFixture
{
public:
    // Resolves the exact binaries the runner provides. A mandatory Layer-C
    // lane must fail loudly when they are missing: this is a harness failure,
    // never a skip.
    static bool resolveBinaries(QString *coreBinary, QString *toadBinary, QString *error);

    LiveCoreFixture(QString coreBinary, QString toadBinary);
    ~LiveCoreFixture();

    LiveCoreFixture(const LiveCoreFixture &) = delete;
    LiveCoreFixture &operator=(const LiveCoreFixture &) = delete;

    // Writes the deterministic alpha/beta fixture and launches the core with
    // every runtime path under the temp root. Returns false with a reason
    // when the process never came up.
    bool start(QString *error);
    // Graceful stop; records whether the process exited normally.
    void stop();
    // stop() + start(): the same root, a fresh core process. The desktop
    // client reconnects on its own backoff.
    bool restart(QString *error);

    QString socketPath() const { return m_socket; }
    QString root() const { return m_temp.path(); }
    QString publicationDir() const { return m_publication; }
    // Core output for failure messages.
    QString output() { return QString::fromUtf8(m_core.readAllStandardError() + m_core.readAllStandardOutput()); }
    bool exitedNormally() const { return m_exitNormal; }

private:
    QStringList coreArguments() const;

    QString m_coreBinary;
    QString m_toadBinary;
    QString m_alphaInterface;
    QString m_betaInterface;
    // A short root keeps the deepest derived socket path (state/<role>/control.sock)
    // under the 104-byte AF_UNIX sun_path limit on darwin, where the default
    // per-class template ("real-core-e2e-test-XXXXXX") pushes it over. The
    // template is anchored at the system temp dir: a bare name would be
    // relative to the test's working directory and the core requires an
    // absolute state_dir.
#ifdef Q_OS_MACOS
    // Darwin sockaddr_un has a 104-byte path limit, including the terminator.
    QTemporaryDir m_temp{QStringLiteral("/tmp/kk-XXXXXX")};
#else
    QTemporaryDir m_temp{QDir::temp().filePath(QStringLiteral("kk-XXXXXX"))};
#endif
    QProcess m_core;
#if defined(Q_OS_MACOS) || defined(Q_OS_WIN)
    QProcess m_nativeInterfaces;
#endif
    QString m_socket;
    QString m_configDir;
    QString m_publication;
    bool m_alphaInterfaceCreated = false;
    bool m_betaInterfaceCreated = false;
    bool m_running = false;
    bool m_exitNormal = true;
};

} // namespace UiTest
