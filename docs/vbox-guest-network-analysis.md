# Диагностика: VirtualBox VM `ubuntu-desktop-vm` — потеря сетевой связности

**Дата анализа:** 2026-09-28
**Хост:** Linux 6.17.0-41-generic, VirtualBox 7.2.2_Ubuntu r170484
**Гость:** Ubuntu 25.10 Desktop (autoinstall-конфигурации в `seed.iso` нет, установка ручная)
**Симптом:** во время установки Ubuntu периодически появляются сообщения об ошибке сетевого подключения.

---

## 1. Краткое резюме

Требование заказчика: гостю нужен «голый физический Wi-Fi» — чтобы трафик гостя выходил
через физический интерфейс хоста, но **не зависел от хостового VPN (AmneziaVPN) и его
сетевого стека**. Заказчик собирается тестировать в гостя VPN-клиент, и хостовый VPN
не должен на него влиять.

Изначально VM была настроена в режиме **Bridged на Wi-Fi хоста** (`wlp0s20f3`).
Этот режим **не работает и не может работать** на Linux с Wi-Fi в managed-режиме.
VirtualBox не создал для гостя вообще никакого L2-пути: ни tap, ни bridge.

Дополнительно обнаружено, что **DNS хоста на 100% маршрутизируется через хостовый VPN**,
поэтому гость в режиме NAT унаследовал бы зависимость от AmneziaVPN даже при
правильно настроенной маршрутизации.

**Выбранный подход (вариант 3):** NAT + изолированная таблица маршрутизации на хосте
+ публичные DNS прямо в гостя + автоматическое определение шлюза при смене сети.
Подробности и ограничения — в разделах 5–7.

---

## 2. Собранные факты (доказательная база)

### 2.1 Конфигурация VM

`~/VirtualBox VMs/ubuntu-desktop-vm/ubuntu-desktop-vm.vbox`:

```xml
<Adapter slot="0" enabled="true" MACAddress="080027ABCDEF" type="82540EM">
  <DisabledModes>
    <NAT localhost-reachable="true"/>
    <InternalNetwork name="intnet"/>
    <NATNetwork name="NatNetwork"/>
  </DisabledModes>
  <BridgedInterface name="wlp0s20f3"/>
</Adapter>
```

- NIC 1 — **Bridged на Wi-Fi**, адаптер E1000 (`82540EM`), статический MAC `080027ABCDEF`
- NAT для этого слота **явно запрещён** (`DisabledModes`)
- NIC 2, NIC 3 — присутствуют, отключены
- ОЗУ 4096 МБ, дисплей VMSVGA, Secure Boot включён, firmware UEFI
- Образ: `/home/nmkartsev/Downloads/ubuntu-25.10-desktop-amd64.iso` + `/home/nmkartsev/seed.iso`

`VBoxManage showvminfo ubuntu-desktop-vm`:
```
State:                       running (since 2026-09-28T09:06:18.510000000)
NIC 1:  MAC: 080027ABCDEF, Attachment: Bridged Interface 'wlp0s20f3',
       Cable connected: on, Trace: off, Type: 82540EM, Reported speed: 0 Mbps,
       Promisc Policy: deny
```

### 2.2 Логи VirtualBox

`~/VirtualBox VMs/ubuntu-desktop-vm/Logs/VBox.log`:
```
:260  CableConnected <integer> = 0x0000000000000001 (1)     ← кабель подключён
:268  IfPolicyPromisc <string>  = "deny" (cb=5)
:602  E1000#0: Chip=82540EM LinkUpDelay=5000ms EthernetCRC=on GSO=enabled ...
```
Поиск по всем сессиям (`VBox.log`, `VBox.log.1`, `.2`, `.3`) на `tap|promisc|bridge|vboxnet`:
**ни одного сообщения о создании tap/bridge нет.**

`~/.config/VirtualBox/VBoxSVC.log` (повторяется на каждом опросе состояния NIC —
строки 19, 62–65, 82–85, 115–122, 215–216):
```
NetIfAdpCtlOut: VBoxNetAdpCtl: Error while retrieving link speed for wlp0s20f3:
                VBoxNetAdpCtl: ioctl failed: Operation not supported
NetIfAdpCtlOut: VBoxNetAdpCtl: Error while retrieving link status for leshy-dns0:
                VBoxNetAdpCtl: ioctl failed: Operation not supported
```

### 2.3 Состояние сетевого стека хоста

Интерфейсы:
```
lo               UNKNOWN  127.0.0.1/8
wlp0s20f3        UP       10.240.219.226/20     ← встроенный Wi-Fi, parentbus pci
docker0          DOWN     172.17.0.1/16
vpn0             UP       10.0.0.81/24          ← туннель AmneziaVPN
enx803f5d095170  DOWN     80:3f:5d:09:51:70     ← USB 10/100/1000 LAN, реально назван @D0
leshy-dns0       UNKNOWN  192.0.2.1/32          ← fake-IP DNS интерфейс leshy
tun2             UNKNOWN  10.33.0.2/24          ← tun2socks
```

Маршруты (ключевые):
```
default dev vpn0 proto static scope link metric 50
default via 10.240.223.250 dev wlp0s20f3 proto dhcp src 10.240.219.226 metric 600
1.1.1.1 via 10.33.0.2 dev tun2
172.25.41.169 dev vpn0 proto static scope link
10.0.0.0/24 dev vpn0 proto kernel scope link src 10.0.0.81 metric 50
+ сотни /32 маршрутов на tun2 и vpn0
```

`ip rule show` — политической маршрутизации нет вообще:
```
0:      from all lookup local
50:     from all to 45.76.163.38 lookup 51890     (единичные исключения Amnezia)
51:     from all to 46.243.227.103 lookup 51890
32766:  from all lookup main
32767:  from all lookup default
```

Процессы:
```
/opt/AmneziaVPN/service/bin/AmneziaVPN-service
/opt/AmneziaVPN/client/bin/AmneziaVPN
/opt/AmneziaVPN/.../client/bin/tun2socks -device tun://tun2 -proxy socks5://…@127.0.0.1:40877
/usr/local/bin/leshy /etc/kikimora/leshy/config.toml
```
`/etc/kikimora/leshy/config.toml`: `listen_address = "127.0.0.1:53053"`, `dns_servers = []`.

Физическое состояние Wi-Fi:
```
$ cat /proc/net/wireless
wlp0s20f3: 0000   56.  -54.  -256   0 0 0 0 0   ← link 56, -54 dBm
$ ip -d link show wlp0s20f3
state UP mode DORMANT
```

Прочее:
```
$ lsmod | grep vbox
vboxnetadp   28672  0      ← 0 ссылок при запущенной VM
vboxnetflt   40960  1
vboxdrv     712704  3 vboxnetadp,vboxnetflt

$ ls /sys/class/net
docker0  @D0  leshy-dns0  lo  tun2  vpn0  wlp0s20f3
                              ← ни tap, ни bridge, ни vboxnet0

$ ip neigh show | grep 08:00:27
                              ← пусто: обмена с гостем не было

$ cat /proc/sys/net/ipv4/ip_forward
1
$ cat /proc/sys/net/ipv4/conf/all/rp_filter
2
```

### 2.4 DNS хоста

`/etc/resolv.conf` → `nameserver 127.0.0.53` (стаб systemd-resolved).
`/run/systemd/resolve/resolv.conf` (апстримы, вбиты статически):
```
nameserver 1.1.1.1
nameserver 1.0.0.1
nameserver 10.50.50.50
nameserver 172.25.41.151
nameserver 172.25.41.226
```

Куда уходит каждый запрос (по таблице маршрутов main):
| Апстрим | Маршрут | Через что |
|---|---|---|
| `1.1.1.1` | `1.1.1.1 via 10.33.0.2 dev tun2` | **Amnezia (tun2socks)** |
| `1.0.0.1` | `default dev vpn0 metric 50` | **Amnezia (vpn0)** |
| `10.50.50.50` | попадает в `10.0.0.0/8` → `default dev vpn0` | **Amnezia (vpn0)** |
| `172.25.41.151/226` | `172.25.41.x dev vpn0` + /32 | **Amnezia (vpn0)** |

**Ни один DNS-апстрим хоста не идёт через физический Wi-Fi.**

### 2.5 Прочее

- Guest Additions в гостя: `6.0.0 r127566` (2018 года) против VBox 7.2.2 →
  в `VBox.log`: `failed with the error VERR_HGCM_SERVICE_NOT_FOUND`
- `seed.iso` не содержит autoinstall-конфигурации и секции `network:` → установщик
  получает сеть через DHCP по умолчанию
- USB passthrough доступен: USB-подсистема встроена в `vboxdrv` (модуля `vboxusb`
  в ядре 6.17 уже нет — он удалён начиная с VBox 6.1)
- В ядре хоста есть `ath9k_htc.ko` и `mt76x0u.ko` (поддержка USB Wi-Fi без DKMS)
- USB-устройства на хосте: хабы, мышь, клавиатура, `0bda:8153` (USB LAN),
  `0bda:4995` (USB-C → 3.5mm). **USB Wi-Fi адаптера нет**

---

## 3. Диагноз

### 3.1 Почему Bridged на Wi-Fi не работает

Мост (bridge) — это коммутатор L2, и он **корректно обслуживает сколько угодно MAC-адресов
одновременно**: хоста, гостя, десяток гостей. В этом смысле гипотеза «мост не может
обслуживать хоста и гостя на одном интерфейсе» неверна.

Проблема в **физической среде**, а не в мосте. Схема:

```
ПРОВОД (коммутатор)                    802.11 managed STA
[tap гостя]──────┐                     [tap гостя]──────┐
[eth0 хоста]─────┼── br0 ── порт        [wlp хоста]──────┴── "br0" ── AP
  MAC A            (MAC A + MAC B + …)     одна ассоциация = 1 MAC в эфире
  MAC B                                  MAC B отбрасывается AP/mac80211
```

Сетевой коммутатор безразличен к числу MAC за портом. Wi-Fi в режиме клиента —
это **одна ассоциация, ровно один MAC-адрес в эфире**. Драйвер `mac80211` в
managed-режиме второй MAC не поддерживает принципиально (исключение — 4-address/WDS,
и то только при включённом WDS на точке доступа). Один радиомодуль = один STA =
один L3-клиент.

Обойти это нельзя ни настройками VirtualBox, ни `iptables`/`ebtables`, ни хостом.

### 3.2 Фактическое состояние

VirtualBox **не создал никакого L2-пути** для гостя:

- в `/sys/class/net` нет ни tap, ни bridge, ни `vboxnet0`
- `vboxnetadp` — 0 ссылок при запущенной VM
- `VBoxManage showvminfo` → `Reported speed: 0 Mbps`
- `VBoxNetAdpCtl: ioctl failed: Operation not supported` — VBox не может даже прочитать
  состояние/скорость линка Wi-Fi-интерфейса
- `ip neigh` не содержит MAC гостя `08:00:27:AB:CD:EF`

Гость подключён к пустоте. Периодические сообщения об ошибке сети в установщике —
следствие этого.

Сопутствующие факторы, усиливающие нестабильность:
- `LinkUpDelay=5000ms` у E1000 — гость видит link-down первые 5 секунд
- Wi-Fi на хосте: link 56, −54 dBm, `mode DORMANT` — слабый сигнал

### 3.3 Встроенный Wi-Fi отдать гостю нельзя принципиально

`wlp0s20f3` — это PCIe-устройство (`parentbus pci`), не USB. VirtualBox **не умеет
PCI/VFIO passthrough** (это только KVM/QEMU). Поэтому «отдать гостю встроенную карту
сырой» невозможно. Даже в KVM это не решило бы задачу: чтобы отдать гостю единственную
Wi-Fi-карту, хост должен её отвязать, то есть хост потеряет Wi-Fi — а хостовый VPN
на Wi-Fi работает.

### 3.4 Что делает VBox при NAT (для сравнения)

В режиме NAT VirtualBox поднимает `vboxnet0` (192.168.56.0/24) и сам настраивает
`ip_forward`, FORWARD и MASQUERADE. Трафик гостя уходит в физический интерфейс, который
выберет **таблица маршрутизации хоста** — а она по умолчанию отправляет всё в
`default dev vpn0 metric 50`, то есть в AmneziaVPN. Отсюда необходимость
изолированной таблицы (раздел 6).

---

## 4. Рассмотренные варианты

| # | Вариант | Гость = независимый STA? | Хостовый VPN влияет? | Железо | Вердикт |
|---|---|---|---|---|---|
| 1 | NAT как есть | нет | **да** (default → vpn0) | — | отвергнут |
| 2 | Bridged на Wi-Fi | — | — | — | **невозможно**, п. 3.1 |
| 3 | **NAT + отдельная таблица маршрутизации** | нет, но IP гостя не проходит через VPN | **нет** | — | **выбран** |
| 4 | USB Wi-Fi стик → USB passthrough | **да, полностью** | **нет** | нужно купить | лучший по изоляции |
| 5 | Host-Only + userspace L2-релей (MAC-over-MAC) | нет (NAT не нужен, но IP статический) | нет | — | отвергнут: хрупко, нужен статический IP вне DHCP-пула, один MAC на весь эфир |
| 6 | 4-address WDS | да | нет | — | отвергнут: требует управления AP |

**Вариант 4** (USB-стик) даёт 100% требуемого: гость владеет радиомодулем, ядро гостя
рулит им напрямую, в хосте не участвует ни IP-стек, ни NAT, ни conntrack, ни Amnezia.
Чипы, работающие в mainline ядра 6.17 без DKMS:

| Чипсет | USB ID | Драйвер | Комментарий |
|---|---|---|---|
| Atheros AR9271 | `168c:9271` | `ath9k_htc` | plug&play, только 2.4 ГГц |
| Atheros AR9580 / AR9485 | `168c:*` | `ath9k_htc` | 5 ГГц, надёжнее |
| MediaTek MT7612U | `14c3:7612` | `mt76x0u` | dual-band, быстрый |
| ~~TP-Link T2U / RTL8812AU / 8821AU / 8814AU~~ | — | — | **нет в mainline**, нужен DKMS |

Вариант 4 выбран не потому что вариант 3 плох, а потому что заказчик хочет
**воспроизводимое решение без закупки оборудования**.

---

## 5. Почему вариант 3 не даёт «сырого Wi-Fi» (осознанная оговорка)

При NAT VirtualBox выполняет MASQUERADE, поэтому во внешней сети гостевой трафик
идёт **с IP и MAC физического интерфейса хоста**. Гость не является отдельным
endpoint'ом с точки зрения сети.

Практические следствия:

- **Плюс:** работает на любой сети, в том числе с 802.1X, каптив-порталом,
  MAC-лимитами и проверками source-IP (BCP38/RPF на границе) — трафик неотличим
  от хостового и уже авторизован.
- **Минус:** гость делит полосу и сессию AP с хостом; счётчики на стороне сети
  суммируются; «чистого» L2-клиента не получается.
- **Минус (важно для теста VPN):** хостовый IP-стек и его netfilter-правила
  остаются в пути. Требование «полностью без сетевого стека хоста» формально
  не выполнено; выполнено требование «VPN хоста не вмешивается».

---

## 6. Воспроизводимость: что меняется при переезде на другой Wi-Fi

Заказчик переносит хост в другую сеть. Меняются: имя физического интерфейса,
шлюз, MTU, DNS-серверы сети, возможно требования к авторизации.

### 6.1 Автоматически определить — можно

**Шлюз.** DHCP всегда ставит default, помеченный `proto dhcp`, — работает на любой сети:
```
$ ip -4 route show dev wlp0s20f3 proto dhcp
default via 10.240.223.250 src 10.240.219.226 metric 600
```
Альтернативы: `nmcli -g IP4.GATEWAY device show $IF`, DHCP-lease.

**Имя интерфейса.** Не хардкодить `wlp0s20f3`: определять как интерфейс, у которого
есть dhcp-default (`ip -4 route show proto dhcp`).

**MTU.** Туннели AP/Wi-Fi дают 1400 — лечится `TCPMSS --clamp-mss-to-pmtu`, работает
при любом MTU. Без этого — PMTU-блэкхолы, которые выглядят как «иногда отваливается сеть».

**IPv6.** У гостя NAT6 нет — отключить IPv6 в гостя, иначе Happy Eyeballs будет ловить
таймауты.

### 6.2 Главная проблема: DNS (найдено при анализе)

**Все пять DNS-апстримов хоста маршрутизируются через AmneziaVPN** (раздел 2.4).
Дополнительно `10.50.50.50` и `172.25.41.151/226` — это внутренние адреса
**этой** корпоративной сети, на другом Wi-Fi они недостижимы.

VBox NAT выдаёт гостю DNS `10.0.2.3` — это прокси на стороне хоста, он резолвит
через `127.0.0.53` → systemd-resolved → эти апстримы → VPN. Следствия:

1. при выключенном хостовом VPN гость **полностью теряет DNS**, хотя маршрутизация жива;
2. на другой сети DNS не работает вообще (апстримы чужие);
3. это прямое нарушение требования «хост не влияет».

**Решение, не зависящее от сети:** убрать хостовский резолвер из контура гостя —
жёстко задать в гостя публичные DNS и не использовать `10.0.2.3`:
```yaml
# /etc/netplan/01-net.yaml в гостя
network:
  version: 2
  ethernets:
    enp0s8:
      dhcp4: true
      dhcp4-overrides:
        use-dns: false
      nameservers:
        addresses: [1.1.1.1, 9.9.9.9]
```
UDP/53 из подсети гостя попадёт под `ip rule` (раздел 7) и уйдёт через физический
линк напрямую. Никакой привязки к конкретной сети.

### 6.3 Что проверить не удалось

В `shell_allowlist` lean-ctx заблокированы: `nft`, `iptables`, `sysctl`, `journalctl`,
`dmesg`, `nmcli`, `resolvectl`, `lsusb`, `fuser`, `bridge`, `7z`, `bsdtar`.
Поэтому **не проверено**:

- **kill switch / nftables-правила AmneziaVPN.** Если AmneziaVPN блокирует egress
  трафика, не идущего в туннель, пакеты гостя (source = IP хоста на Wi-Fi) будут срезаны,
  и вариант 3 окажется неработоспособен. Проверка:
  ```bash
  sudo nft list ruleset | grep -iE "reject|drop|mark|meta oif"
  ```
  Если найден kill switch — вариант 3 отвергается, остаётся вариант 4.
- точный набор активных nftables-правил и содержимое `resolved.conf` по умолчанию;
- состояние `rp_filter`, если leshy переписывает его во время работы.

---

## 7. Скелет решения (вариант 3)

```bash
# 1. Перевести NIC в NAT
VBoxManage modifyvm ubuntu-desktop-vm --nic1 nat --nictype1 virtio
VBoxManage controlvm ubuntu-desktop-vm poweroff && VBoxManage startvm ubuntu-desktop-vm
# → появится vboxnet0, 192.168.56.0/24; VBox сам включит ip_forward/FORWARD/MASQUERADE

# 2. Постоянные системные настройки
echo 'net.ipv4.ip_forward = 1' | sudo tee /etc/sysctl.d/90-vbox-guest-wan.conf
echo 'net.ipv4.conf.all.rp_filter = 2'          | sudo tee -a /etc/sysctl.d/90-vbox-guest-wan.conf
sudo sysctl --system

# 3. Изолированная таблица маршрутизации
sudo ip rule  add from 192.168.56.0/24 lookup 100
sudo ip route add 192.168.56.0/24 dev vboxnet0 table 100   # ОБЯЗАТЕЛЬНО: иначе default
                                                          # из table 100 уведёт ответы
                                                          # гостя в Wi-Fi
sudo ip route add default via 10.240.223.250 dev wlp0s20f3 table 100

# 4. Защита от PMTU-блэкхолов
sudo iptables -t mangle -A FORWARD -s 192.168.56.0/24 -p tcp \
     --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu
```

Диспетчер `/etc/NetworkManager/dispatcher.d/90-vbox-guest-wan` (идемпотентно, при
`up` / `dhcp4-change` / `pre-down` физического интерфейса) — именно он делает решение
**воспроизводимым**: заново определяет интерфейс и шлюз и переписывает `default`
в таблице 100 под текущую сеть. Содержимое — в отдельном файле (TODO).

**Проверка работоспособности:**
```bash
ip route get 1.1.1.1 from 192.168.56.100 iif vboxnet0   # → default via … dev wlp0s20f3
# в гостя:
ip route; ping -c3 1.1.1.1; dig @1.1.1.1 example.com
# в госте НЕ должен работать: ping на адреса туннеля Amnezia
```

---

## 8. Открытые вопросы

1. Есть ли kill switch / блокирующие nftables-правила у AmneziaVPN? → определяет
   жизнеспособность варианта 3 (раздел 6.3). **Проверить первым делом.**
2. Переименованный USB LAN интерфейс хоста называется `@D0` (кривое имя). Если
   понадобится бридж на проводной адаптер — бриджить именно `@D0`.
3. Guest Additions в гостя устарели (`6.0.0 r127566`) → `VERR_HGCM_SERVICE_NOT_FOUND`;
   стоит обновить до 7.2.2, иначе не будет телеметрии и общих папок.
4. `seed.iso` без autoinstall-конфигурации — установка идёт вручную, сеть берётся
   по DHCP. Если нужна воспроизводимая установка, стоит описать `#network-config`
   в `user-data`.
5. Нужно ли гостю доверять корпоративной сети без VPN. Если сеть блокирует egress
   для неавторизованных клиентов, гость не получит интернет — это ограничение сети,
   а не конфигурации. Для сценария «тестируем VPN-клиент в гостя» это как раз
   может быть желаемым поведением (проверка «работает ли клиент, когда хост под VPN»).

---

## 9. Приложение: команды для самопроверки

```bash
# состояние L2-пути гостя
ls /sys/class/net | grep -E 'vboxnet|tap|br'
lsmod | grep vboxnetadp
VBoxManage showvminfo ubuntu-desktop-vm | grep "NIC 1"

# шлюз физической сети (переносимо)
ip -4 route show dev wlp0s20f3 proto dhcp

# утечка DNS в VPN
cat /run/systemd/resolve/resolv.conf
for s in 1.1.1.1 10.50.50.50 172.25.41.151; do ip route get "$s"; done

# риск kill switch
sudo nft list ruleset | grep -iE 'reject|drop|mark|meta oif'

# обмен с гостем
ip neigh show | grep 08:00:27
```
