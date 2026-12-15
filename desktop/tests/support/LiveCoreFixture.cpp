#include "LiveCoreFixture.h"

#include <QDir>
#include <QDebug>
#include <QElapsedTimer>
#include <QFile>
#include <QFileInfo>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QStandardPaths>
#include <QUuid>
#include <QTest>
#include <utility>

namespace UiTest {

namespace {
bool writeText(const QString &path, const QString &text)
{
    QFile file(path);
    if (!file.open(QIODevice::WriteOnly | QIODevice::Truncate)) return false;
    return file.write(text.toUtf8()) == text.toUtf8().size();
}

// One deterministic role: OpenConnect against a documentation-only IP and
// credentials that only exist inside the temp root. A literal IP avoids
// depending on the VM's DNS while the fake Toad answers locally, so nothing
// here reaches a real VPN endpoint.
QString roleConfig(const QString &root, const QString &name, const QStringList &profiles,
                   const QString &interfaceName, const QString &address, int rulePriority)
{
    QStringList quoted;
    quoted.reserve(profiles.size());
    for (const QString &profile : profiles)
        quoted << QStringLiteral("\"") + profile + QStringLiteral("\"");
    const QString passwordFile = QDir(root).filePath(name + QStringLiteral(".password"));
    if (!writeText(passwordFile, QStringLiteral("fixture-secret\n"))) return {};
    const QStringList sections{
        QStringLiteral("name = \"%1\"").arg(name),
        QStringLiteral("protocol = \"openconnect\""),
        QStringLiteral("leshy_zone = \"fixture-%1\"").arg(name),
        QStringLiteral("interface = \"%1\"").arg(interfaceName),
        QStringLiteral("mtu = 1380"),
        QStringLiteral("state_dir = \"%1\"").arg(QDir(root).filePath(QStringLiteral("state/%1").arg(name))),
        QStringLiteral("address = [\"%1\"]").arg(address),
        QStringLiteral("profiles = [%1]").arg(quoted.join(QStringLiteral(", "))),
        QStringLiteral(""),
        QStringLiteral("[endpoint_policy]"),
        QStringLiteral("source = \"native\""),
        QStringLiteral("rule_priority = %1").arg(rulePriority),
        QStringLiteral(""),
        QStringLiteral("[openconnect]"),
        QStringLiteral("gateway = \"198.51.100.1\""),
        QStringLiteral("username = \"fixture-%1\"").arg(name),
        QStringLiteral("password_file = \"%1\"").arg(passwordFile),
        QStringLiteral("vpn_protocol = \"anyconnect\""),
        QStringLiteral("token_mode = \"none\""),
    };
    // root already IS the configs directory (--config-dir scans it).
    const QString path = QDir(root).filePath(QStringLiteral("%1.toml").arg(name));
    return writeText(path, sections.join(QStringLiteral("\n")) + QStringLiteral("\n")) ? path : QString{};
}
} // namespace

bool LiveCoreFixture::resolveBinaries(QString *coreBinary, QString *toadBinary, QString *error)
{
    const QString core = qEnvironmentVariable("KIKIMORA_CORE_BINARY");
    const QString toad = qEnvironmentVariable("KIKIMORA_FAKE_TOAD_BINARY");
    if (core.isEmpty() || toad.isEmpty()) {
        *error = QStringLiteral("Layer C is mandatory: KIKIMORA_CORE_BINARY and "
                                "KIKIMORA_FAKE_TOAD_BINARY must point at the built "
                                "kikimora-core and fake-toad helper (the required-suite "
                                "runner builds both)");
        return false;
    }
    if (!QFileInfo::exists(core) || !QFileInfo::exists(toad)) {
        *error = QStringLiteral("KIKIMORA_CORE_BINARY/KIKIMORA_FAKE_TOAD_BINARY point at missing files: %1 %2")
                     .arg(core, toad);
        return false;
    }
    *coreBinary = core;
    *toadBinary = toad;
    return true;
}

LiveCoreFixture::LiveCoreFixture(QString coreBinary, QString toadBinary)
    : m_coreBinary(std::move(coreBinary))
    , m_toadBinary(std::move(toadBinary))
    , m_alphaInterface(QStringLiteral("kka%1").arg(QUuid::createUuid().toString(QUuid::Id128).left(8)))
    , m_betaInterface(QStringLiteral("kkb%1").arg(QUuid::createUuid().toString(QUuid::Id128).left(8)))
{
    m_core.setProcessChannelMode(QProcess::SeparateChannels);
}

LiveCoreFixture::~LiveCoreFixture()
{
    stop();
}

QStringList LiveCoreFixture::coreArguments() const
{
    // The exact hermetic serve line (roadmap §12.6): every mutable surface
    // lives under the temp root and diagnostics ambient host sources are off.
    return {
        QStringLiteral("serve"),
        QStringLiteral("--config-dir"), QDir(m_temp.path()).filePath(QStringLiteral("configs")),
        QStringLiteral("--state-dir"), QDir(m_temp.path()).filePath(QStringLiteral("state")),
        // Layer-C exercises the installed Go-owned lifecycle contract. A
        // state-dir without this cutover file deliberately leaves lifecycle
        // ownership legacy and keeps the desired/default authority gate shut.
        QStringLiteral("--ownership-config"), QDir(m_temp.path()).filePath(QStringLiteral("ownership.toml")),
        QStringLiteral("--role-state-dir"), QDir(m_temp.path()).filePath(QStringLiteral("state/toads")),
        QStringLiteral("--secrets-dir"), QDir(m_temp.path()).filePath(QStringLiteral("secrets")),
        QStringLiteral("--leshy-publication-dir"), m_publication,
        QStringLiteral("--leshy-config"), QDir(m_temp.path()).filePath(QStringLiteral("leshy/config.toml")),
        QStringLiteral("--routing-dir"), QDir(m_temp.path()).filePath(QStringLiteral("leshy/domains")),
        QStringLiteral("--bypass-config"), QDir(m_temp.path()).filePath(QStringLiteral("leshy/bypass.json")),
        QStringLiteral("--endpoint-provider-dir"), QDir(m_temp.path()).filePath(QStringLiteral("providers")),
        // Keep the private startup gate inside this fixture's writable temp
        // root; the packaged default under /run/kikimora is root-owned.
        QStringLiteral("--leshy-startup-gate-socket"), QDir(m_temp.path()).filePath(QStringLiteral("leshy-startup.sock")),
        QStringLiteral("--socket"), m_socket,
        QStringLiteral("--toad-binary"), m_toadBinary,
        QStringLiteral("--diagnostics-host-sources=false"),
        // The owned core must never restart the host's real Leshy unit after
        // routing/bypass writes (the matrix round trips exercise exactly
        // those); the no-op hook stands in for "systemctl restart leshy".
        QStringLiteral("--leshy-reload=false"),
    };
}

namespace {

#if defined(Q_OS_MACOS) || defined(Q_OS_WIN)
bool startNativeInterfaces(QProcess &process, QString &alpha, QString &beta, QString *error)
{
    const QString helper = qEnvironmentVariable("KIKIMORA_FIXTURE_INTERFACES_BINARY");
    if (helper.isEmpty() || !QFileInfo::exists(helper)) {
        *error = QStringLiteral("Layer C requires KIKIMORA_FIXTURE_INTERFACES_BINARY");
        return false;
    }
    process.setProcessChannelMode(QProcess::SeparateChannels);
    process.start(helper, {alpha, beta});
    if (!process.waitForStarted(5000)) {
        *error = QStringLiteral("cannot start native interface fixture: %1").arg(process.errorString());
        return false;
    }
    QElapsedTimer timer;
    timer.start();
    QByteArray output;
    while (timer.elapsed() < 45000 && process.state() != QProcess::NotRunning) {
        process.waitForReadyRead(500);
        output += process.readAllStandardOutput();
        if (output.contains('\n')) {
            const QJsonArray names = QJsonDocument::fromJson(output.trimmed()).array();
            if (names.size() == 2 && names[0].isString() && names[1].isString() &&
                names[0].toString() != names[1].toString()) {
                alpha = names[0].toString();
                beta = names[1].toString();
                return true;
            }
            break;
        }
    }
    *error = QStringLiteral("native interface fixture did not become ready: %1 %2")
                 .arg(QString::fromUtf8(output), QString::fromUtf8(process.readAllStandardError()));
    process.closeWriteChannel();
    if (!process.waitForFinished(5000)) {
        process.kill();
        process.waitForFinished(5000);
    }
    return false;
}

void stopNativeInterfaces(QProcess &process)
{
    if (process.state() == QProcess::NotRunning)
        return;
    process.closeWriteChannel();
    if (!process.waitForFinished(10000)) {
        process.kill();
        process.waitForFinished(5000);
        qWarning() << "native interface fixture did not stop gracefully";
    } else if (process.exitStatus() != QProcess::NormalExit || process.exitCode() != 0) {
        qWarning() << "native interface fixture failed:" << process.readAllStandardError();
    }
}
#else
// ready-toad resolves the configured interface and the addresses currently on
// it. The dummy devices must therefore exist with an IPv4 address; the lab
// guest and hosted runners grant passwordless sudo, so the fixture provisions
// them itself instead of depending on an undocumented host step.
bool ensureFixtureInterface(const QString &name, const QString &address, QString *error)
{
    if (QFileInfo::exists(QStringLiteral("/sys/class/net/%1").arg(name))) {
        *error = QStringLiteral("fixture interface name is already in use: %1").arg(name);
        return false;
    }
    const int added = QProcess::execute(QStringLiteral("sudo"),
                                        {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                                         QStringLiteral("add"), name, QStringLiteral("type"), QStringLiteral("dummy")});
    if (added != 0) {
        *error = QStringLiteral("cannot create fixture interface %1 (ip link add exit %2)").arg(name).arg(added);
        return false;
    }
    const QString nmcli = QStandardPaths::findExecutable(QStringLiteral("nmcli"));
    if (!nmcli.isEmpty()) {
        QProcess networkManager;
        networkManager.start(nmcli, {QStringLiteral("-t"), QStringLiteral("-f"),
                                     QStringLiteral("RUNNING"), QStringLiteral("general")});
        if (!networkManager.waitForStarted(3000) || !networkManager.waitForFinished(3000)) {
            networkManager.kill();
            networkManager.waitForFinished();
            QProcess::execute(QStringLiteral("sudo"),
                              {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                               QStringLiteral("delete"), QStringLiteral("dev"), name});
            *error = QStringLiteral("cannot query NetworkManager before creating fixture interface %1")
                         .arg(name);
            return false;
        }
        if (networkManager.exitStatus() != QProcess::NormalExit || networkManager.exitCode() != 0) {
            const QByteArray output = networkManager.readAllStandardError();
            if (!output.contains("NetworkManager is not running")) {
                QProcess::execute(QStringLiteral("sudo"),
                                  {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                                   QStringLiteral("delete"), QStringLiteral("dev"), name});
                *error = QStringLiteral("cannot query NetworkManager before creating fixture interface %1: %2")
                             .arg(name, QString::fromUtf8(output).trimmed());
                return false;
            }
        } else if (networkManager.readAllStandardOutput().trimmed() == QByteArrayLiteral("running")) {
            const int unmanaged = QProcess::execute(QStringLiteral("sudo"),
                                                    {QStringLiteral("-n"), nmcli,
                                                     QStringLiteral("device"), QStringLiteral("set"), name,
                                                     QStringLiteral("managed"), QStringLiteral("no")});
            if (unmanaged != 0) {
                QProcess::execute(QStringLiteral("sudo"),
                                  {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                                   QStringLiteral("delete"), QStringLiteral("dev"), name});
                *error = QStringLiteral("cannot mark fixture interface %1 unmanaged in NetworkManager (nmcli exit %2)")
                             .arg(name).arg(unmanaged);
                return false;
            }
        }
    }
    const int addressed = QProcess::execute(QStringLiteral("sudo"),
                                            {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("address"),
                                             QStringLiteral("add"), address, QStringLiteral("dev"), name});
    if (addressed != 0) {
        QProcess::execute(QStringLiteral("sudo"),
                          {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                           QStringLiteral("delete"), QStringLiteral("dev"), name});
        *error = QStringLiteral("cannot address fixture interface %1 (ip address add exit %2)").arg(name).arg(addressed);
        return false;
    }
    const int raised = QProcess::execute(QStringLiteral("sudo"),
                                         {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                                          QStringLiteral("set"), name, QStringLiteral("up")});
    if (raised != 0) {
        QProcess::execute(QStringLiteral("sudo"),
                          {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                           QStringLiteral("delete"), QStringLiteral("dev"), name});
        *error = QStringLiteral("cannot raise fixture interface %1 (ip link set exit %2)").arg(name).arg(raised);
        return false;
    }
    return true;
}

void removeFixtureInterface(const QString &name, bool *created)
{
    if (!*created)
        return;
    const int removed = QProcess::execute(QStringLiteral("sudo"),
                                          {QStringLiteral("-n"), QStringLiteral("ip"), QStringLiteral("link"),
                                           QStringLiteral("delete"), QStringLiteral("dev"), name});
    if (removed == 0) {
        *created = false;
    } else {
        qWarning().noquote() << QStringLiteral("cannot remove owned fixture interface %1 (ip link delete exit %2)")
                                    .arg(name).arg(removed);
    }
}
#endif

} // namespace

bool LiveCoreFixture::start(QString *error)
{
    QElapsedTimer timer;
    timer.start();

    QDir root(m_temp.path());
    if (!root.exists()) {
        *error = QStringLiteral("temp root disappeared");
        return false;
    }
    root.mkpath(QStringLiteral("configs"));
    root.mkpath(QStringLiteral("state"));
    root.mkpath(QStringLiteral("state/toads"));
    root.mkpath(QStringLiteral("secrets"));
    root.mkpath(QStringLiteral("providers"));
    root.mkpath(QStringLiteral("publication"));
    root.mkpath(QStringLiteral("leshy/domains"));
    m_configDir = root.filePath(QStringLiteral("configs"));
    m_publication = root.filePath(QStringLiteral("publication"));
    m_socket = root.filePath(QStringLiteral("core.sock"));

    if (!writeText(root.filePath(QStringLiteral("ownership.toml")),
                   QStringLiteral("routing_owner = \"go\"\ntunnel_owner = \"go\"\nendpoint_owner = \"go\"\n"))) {
        *error = QStringLiteral("cannot write the Go-owned Layer-C ownership fixture");
        return false;
    }
    writeText(root.filePath(QStringLiteral("configs/profiles.list")), QStringLiteral("work\nhome\n"));
#if defined(Q_OS_MACOS) || defined(Q_OS_WIN)
    if (!startNativeInterfaces(m_nativeInterfaces, m_alphaInterface, m_betaInterface, error))
        return false;
#else
    if (!ensureFixtureInterface(m_alphaInterface, QStringLiteral("10.0.0.2/32"), error))
        return false;
    m_alphaInterfaceCreated = true;
    if (!ensureFixtureInterface(m_betaInterface, QStringLiteral("10.0.0.3/32"), error)) {
        removeFixtureInterface(m_alphaInterface, &m_alphaInterfaceCreated);
        return false;
    }
    m_betaInterfaceCreated = true;
#endif
    QFile::remove(m_socket);
    const QString alpha = roleConfig(m_configDir, QStringLiteral("alpha"),
                                     {QStringLiteral("default"), QStringLiteral("home")},
                                     m_alphaInterface, QStringLiteral("10.0.0.2/32"), 50);
    const QString beta = roleConfig(m_configDir, QStringLiteral("beta"),
                                    {QStringLiteral("default"), QStringLiteral("work")},
                                    m_betaInterface, QStringLiteral("10.0.0.3/32"), 51);
    if (alpha.isEmpty() || beta.isEmpty()) {
        *error = QStringLiteral("cannot write deterministic role configs (alpha=%1 beta=%2) configs=%3")
                     .arg(alpha, beta, m_configDir);
        return false;
    }
    writeText(root.filePath(QStringLiteral("leshy/domains/alpha.txt")),
              QStringLiteral("# alpha fixture list\nchatgpt.com\n*.openai.com\n"));
    writeText(root.filePath(QStringLiteral("leshy/domains/beta.txt")),
              QStringLiteral("# beta fixture list\nad-tech.ru\n"));
    // The restart marker must stay inside the temp root.
    QProcessEnvironment env = QProcessEnvironment::systemEnvironment();
    env.insert(QStringLiteral("KIKIMORA_RESTART_MARKER"),
               root.filePath(QStringLiteral("core-restart.pending")));
    m_core.setProcessEnvironment(env);

    m_core.start(m_coreBinary, coreArguments());
    if (!m_core.waitForStarted(5000)) {
        *error = QStringLiteral("core did not start: %1 (%2)")
                     .arg(m_core.errorString(), QString::fromUtf8(m_core.readAllStandardError()));
        return false;
    }
    m_running = true;
    // Wait for the control socket: the core binds it in Serve after the
    // managed-authority startup sequence wrote the generated config.
    while (!QFileInfo::exists(m_socket)) {
        if (m_core.state() != QProcess::Running) {
            *error = QStringLiteral("core exited before binding %1: %2")
                         .arg(m_socket, QString::fromUtf8(m_core.readAllStandardError()));
            m_running = false;
            return false;
        }
        if (timer.elapsed() > 20000) {
            *error = QStringLiteral("core never bound %1 within 20s; stderr: %2")
                         .arg(m_socket, QString::fromUtf8(m_core.readAllStandardError()));
            return false;
        }
        QTest::qWait(50);
    }
    // The generated config is written during startup authority; once present,
    // every zone route_target must live under the shared publication root.
    const QString generated = root.filePath(QStringLiteral("leshy/config.toml"));
    while (!QFileInfo::exists(generated)) {
        if (timer.elapsed() > 20000) {
            *error = QStringLiteral("core never wrote %1; stderr: %2")
                         .arg(generated, QString::fromUtf8(m_core.readAllStandardError()));
            return false;
        }
        QTest::qWait(50);
    }
    QFile config(generated);
    if (!config.open(QIODevice::ReadOnly)) {
        *error = QStringLiteral("cannot read %1").arg(generated);
        return false;
    }
    const QStringList lines = QString::fromUtf8(config.readAll()).split(QLatin1Char('\n'));
    bool sawRouteTarget = false;
    for (const QString &line : lines) {
        if (!line.startsWith(QStringLiteral("route_target"))) continue;
        sawRouteTarget = true;
        // route_target = "<path>": the zone must publish under the shared
        // root. The generated config is TOML, so a Windows path arrives as
        // an escaped basic string ("C:\\Users\\..."): unescape it, then
        // normalize both sides to forward slashes.
        QString value = line.section(QLatin1Char('"'), 1, 1);
        value.replace(QLatin1String("\\\\"), QLatin1String("\\"));
        value = QDir::fromNativeSeparators(value);
        const QString root = QDir::fromNativeSeparators(m_publication);
        if (!value.startsWith(root)) {
            *error = QStringLiteral("generated route target escaped the publication root: %1")
                         .arg(value);
            return false;
        }
    }
    if (!sawRouteTarget) {
        // The alpha/beta lists guarantee zones; a config without targets means
        // the fixture data did not reach the generator.
        *error = QStringLiteral("generated config %1 carries no route_target").arg(generated);
        return false;
    }

    // The control socket is bound before the asynchronous underlay observer
    // publishes its first physical path. Tests that connect a role immediately
    // after start() would race that initial snapshot and leave endpoint
    // recovery in flight. Wait for the authoritative IPv4 path used by the
    // fixture's documentation-only endpoint before exposing the fixture.
    QElapsedTimer underlayTimer;
    underlayTimer.start();
    QByteArray lastStatus;
    while (underlayTimer.elapsed() < 10000) {
        if (m_core.state() == QProcess::NotRunning) {
            *error = QStringLiteral("core exited before underlay readiness (exit %1): %2")
                         .arg(m_core.exitCode()).arg(output());
            m_running = false;
            return false;
        }
        QProcess status;
        status.start(m_coreBinary, {QStringLiteral("status"), QStringLiteral("--socket"),
                                    m_socket, QStringLiteral("--json")});
        if (status.waitForFinished(1000) && status.exitStatus() == QProcess::NormalExit &&
            status.exitCode() == 0) {
            lastStatus = status.readAllStandardOutput();
            QJsonParseError parseError;
            const QJsonDocument document = QJsonDocument::fromJson(lastStatus, &parseError);
            if (parseError.error == QJsonParseError::NoError && document.isObject()) {
                const QJsonObject underlay = document.object().value(QStringLiteral("underlay")).toObject();
                const QJsonObject ipv4 = underlay.value(QStringLiteral("ipv4")).toObject();
                if (ipv4.value(QStringLiteral("ifindex")).toInt() > 0)
                    return true;
            }
        } else {
            status.kill();
            status.waitForFinished(1000);
            lastStatus = status.readAllStandardError();
        }
        QTest::qWait(100);
    }
    *error = QStringLiteral("core did not publish an IPv4 underlay path within 10s; last status: %1; core: %2")
                 .arg(QString::fromUtf8(lastStatus).trimmed(), output());
    return false;
}

void LiveCoreFixture::stop()
{
    if (m_running) {
        m_running = false;
#ifdef Q_OS_WIN
        // A console Go process does not receive WM_CLOSE from QProcess::terminate.
        // Killing it also closes the Core's child job objects.
        m_core.kill();
#else
        m_core.terminate();
#endif
        if (!m_core.waitForFinished(5000)) {
            m_core.kill();
            m_core.waitForFinished(2000);
        }
        m_exitNormal = m_core.exitStatus() == QProcess::NormalExit;
    }
#if defined(Q_OS_MACOS) || defined(Q_OS_WIN)
    stopNativeInterfaces(m_nativeInterfaces);
#else
    removeFixtureInterface(m_betaInterface, &m_betaInterfaceCreated);
    removeFixtureInterface(m_alphaInterface, &m_alphaInterfaceCreated);
#endif
}

bool LiveCoreFixture::restart(QString *error)
{
    stop();
#ifndef Q_OS_WIN
    // The restarted local core regenerates its privileged credential: the
    // hardened key DACL (§31.6) grants SYSTEM/Administrators only, so an
    // unelevated same-user core could never read the previous file back.
    // A production restart runs as SYSTEM and reuses the key; this fixture
    // is a local install with no Leshy peer holding the old credential.
    QFile::remove(QDir(m_temp.path()).filePath(QStringLiteral("state/control-route-auth.key")));
#endif
    return start(error);
}

} // namespace UiTest
