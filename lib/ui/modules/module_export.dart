import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:path_provider/path_provider.dart';

/// 模块包统一落在应用文档目录的 Candy/modules 下，
/// 方便用「文件」App 直接拷走、比对或再安装。
Future<Directory> moduleArchiveDirectory() async {
  if (Platform.isAndroid) {
    final directory = Directory('/storage/emulated/0/Download/Candy/modules');
    await directory.create(recursive: true);
    return directory;
  }
  final documents = await getApplicationDocumentsDirectory();
  final directory = Directory('${documents.path}/Candy/modules');
  await directory.create(recursive: true);
  return directory;
}

/// 保存模块 zip 到模块目录，返回写好的完整路径。
Future<String> saveModuleArchive(Uint8List bytes, String name) async {
  final directory = await moduleArchiveDirectory();
  final file = File('${directory.path}/$name');
  await file.writeAsBytes(bytes);
  return file.path;
}

/// 整包格式：一个 zip 里装多个模块 zip + bundle.json 清单。
const moduleBundleManifest = 'bundle.json';

/// 把多个模块 zip 打成一个整包 zip（store 模式，内层 zip 本身已压缩）。
Uint8List buildModuleBundle(
  Map<String, Uint8List> packages, {
  required String source,
}) {
  final manifest = jsonEncode({
    'format': 'candy-module-bundle',
    'version': 1,
    'source': source,
    'createdAt': DateTime.now().toIso8601String(),
    'modules': packages.keys.toList(),
  });
  return buildStoreZip({
    moduleBundleManifest: Uint8List.fromList(utf8.encode(manifest)),
    for (final entry in packages.entries) 'modules/${entry.key}': entry.value,
  });
}

/// 生成不压缩的 zip（store 模式）。模块包只有两个小文本文件，
/// 不压缩也能被 Go 侧的 zip 读取器正常安装，省掉一个第三方依赖。
Uint8List buildStoreZip(Map<String, Uint8List> files) {
  final output = BytesBuilder(copy: false);
  final central = BytesBuilder(copy: false);
  var offset = 0;
  for (final entry in files.entries) {
    final name = entry.key;
    final data = entry.value;
    final crc = _crc32(data, 0, data.length);
    final local = _header(name, data.length, crc, local: true);
    output
      ..add(local)
      ..add(data);
    central.add(_header(name, data.length, crc, local: false, offset: offset));
    offset += local.length + data.length;
  }
  final directory = central.toBytes();
  final end = Uint8List(22)
    ..buffer.asByteData().setUint32(0, 0x06054b50, Endian.little)
    ..buffer.asByteData().setUint16(8, files.length, Endian.little)
    ..buffer.asByteData().setUint16(10, files.length, Endian.little)
    ..buffer.asByteData().setUint32(12, directory.length, Endian.little)
    ..buffer.asByteData().setUint32(16, offset, Endian.little);
  output
    ..add(directory)
    ..add(end);
  return output.toBytes();
}

Uint8List _header(
  String name,
  int size,
  int crc, {
  required bool local,
  int offset = 0,
}) {
  final nameBytes = _binary(name);
  final bytes = Uint8List(local ? 30 : 46);
  final data = bytes.buffer.asByteData();
  if (local) {
    data.setUint32(0, 0x04034b50, Endian.little);
    data.setUint16(4, 10, Endian.little);
    data.setUint16(6, 0, Endian.little);
    data.setUint16(8, 0, Endian.little);
    data.setUint16(10, 0, Endian.little);
    data.setUint16(12, 0x21, Endian.little);
    data.setUint32(14, crc, Endian.little);
    data.setUint32(18, size, Endian.little);
    data.setUint32(22, size, Endian.little);
    data.setUint16(26, nameBytes.length, Endian.little);
    data.setUint16(28, 0, Endian.little);
  } else {
    data.setUint32(0, 0x02014b50, Endian.little);
    data.setUint16(4, 20, Endian.little);
    data.setUint16(6, 10, Endian.little);
    data.setUint16(8, 0, Endian.little);
    data.setUint16(10, 0, Endian.little);
    data.setUint16(12, 0, Endian.little);
    data.setUint16(14, 0x21, Endian.little);
    data.setUint32(16, crc, Endian.little);
    data.setUint32(20, size, Endian.little);
    data.setUint32(24, size, Endian.little);
    data.setUint16(28, nameBytes.length, Endian.little);
    data.setUint16(30, 0, Endian.little);
    data.setUint16(32, 0, Endian.little);
    data.setUint16(34, 0, Endian.little);
    data.setUint16(36, 0, Endian.little);
    data.setUint32(38, 0, Endian.little);
    data.setUint32(42, offset, Endian.little);
  }
  return Uint8List.fromList([...bytes, ...nameBytes]);
}

List<int> _binary(String value) => utf8.encode(value);

int _crc32(Uint8List data, int start, int length) {
  var crc = 0xffffffff;
  for (var index = start; index < start + length; index++) {
    crc ^= data[index];
    for (var bit = 0; bit < 8; bit++) {
      crc = (crc & 1) == 1 ? (crc >> 1) ^ 0xedb88320 : crc >> 1;
    }
  }
  return crc ^ 0xffffffff;
}