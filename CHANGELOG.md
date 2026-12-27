# Changelog

## [0.17.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.16.0...v0.17.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **k8s:** extraArgs of the Cluster document refuses flags that v0.16.0 accepted. Remove them from the document before the upgrade: a node refuses a config or an image while one is set. For etcd these are name, data-dir, initial-cluster, initial-cluster-state, initial-advertise-peer-urls, advertise-client-urls, listen-client-urls, listen-peer-urls, cert-file, key-file, client-cert-auth, trusted-ca-file, peer-cert-file, peer-key-file, peer-client-cert-auth, peer-trusted-ca-file, config-file, listen-client-http-urls and wal-dir. Do not just remove data-dir or wal-dir if it points below /var/lib/etcd, because etcd then starts without its data. Reinstall that control plane instead. For kube-controller-manager they are kubeconfig, authentication-kubeconfig, authorization-kubeconfig, client-ca-file, requestheader-client-ca-file, root-ca-file, service-account-private-key-file, use-service-account-credentials and master. For kube-scheduler they are kubeconfig, authentication-kubeconfig, authorization-kubeconfig and master.

### Features

* **k8s:** make kube-proxy optional ([#191](https://github.com/chalkos-dev/chalkos-k8s/issues/191)) ([aa6ab7b](https://github.com/chalkos-dev/chalkos-k8s/commit/aa6ab7b534db797a7dcaf1c6abd55b82b3a174ce))
* **k8s:** recover etcd from the last control plane ([#225](https://github.com/chalkos-dev/chalkos-k8s/issues/225)) ([00ab3fe](https://github.com/chalkos-dev/chalkos-k8s/commit/00ab3fe282d7cdfa58bc72b0490746957d69cf82))
* **k8s:** reserve etcd's restart for a delivery ([#218](https://github.com/chalkos-dev/chalkos-k8s/issues/218)) ([bfdb7c7](https://github.com/chalkos-dev/chalkos-k8s/commit/bfdb7c7b26dec88479c61b4865e9473ec212055a))
* **k8s:** sandbox the agent, the VIP election and the preparation units ([#203](https://github.com/chalkos-dev/chalkos-k8s/issues/203)) ([8aa9e2f](https://github.com/chalkos-dev/chalkos-k8s/commit/8aa9e2f3feb57eeb44280223a261797e858355a6))
* **k8s:** wait for the cluster's own CNI after a reboot ([#210](https://github.com/chalkos-dev/chalkos-k8s/issues/210)) ([51ed2fd](https://github.com/chalkos-dev/chalkos-k8s/commit/51ed2fd2caaca465abc2282656dd85d5a4274bfe))
* **k8s:** wait for the cluster's own CNI after a restart of the node ([51ed2fd](https://github.com/chalkos-dev/chalkos-k8s/commit/51ed2fd2caaca465abc2282656dd85d5a4274bfe))


### Bug Fixes

* **agent:** do not count a node uncordoned by hand as cordoned ([#219](https://github.com/chalkos-dev/chalkos-k8s/issues/219)) ([6abd491](https://github.com/chalkos-dev/chalkos-k8s/commit/6abd4917d05a555400646cfa95053837eabce99f))
* **agent:** do not count a status from before the node's boot ([#222](https://github.com/chalkos-dev/chalkos-k8s/issues/222)) ([b0579c3](https://github.com/chalkos-dev/chalkos-k8s/commit/b0579c3b4dee1f3bebe65bed10a75f1f2e60fc70))
* **agent:** resume a bootstrap that failed after its marker ([#205](https://github.com/chalkos-dev/chalkos-k8s/issues/205)) ([fee7373](https://github.com/chalkos-dev/chalkos-k8s/commit/fee73730f4affb3b59a84de5aa5a75833416be75))
* **agent:** stop saying that a failed drain leaves the node cordoned ([#193](https://github.com/chalkos-dev/chalkos-k8s/issues/193)) ([95d140e](https://github.com/chalkos-dev/chalkos-k8s/commit/95d140e1894a0777ce9d44fa0fcf542718a64d55))
* **agent:** wait for etcd's new pod before the next control plane ([#188](https://github.com/chalkos-dev/chalkos-k8s/issues/188)) ([2588efa](https://github.com/chalkos-dev/chalkos-k8s/commit/2588efaaf216cbe151823a684ec59e53bc4523e0))
* **k8s:** build images without flannel ([#190](https://github.com/chalkos-dev/chalkos-k8s/issues/190)) ([7b73d96](https://github.com/chalkos-dev/chalkos-k8s/commit/7b73d967080386513ccfeb818061fa28f93ae1a5))
* **k8s:** find the boot of a node without a cluster healthy ([#197](https://github.com/chalkos-dev/chalkos-k8s/issues/197)) ([01e00a5](https://github.com/chalkos-dev/chalkos-k8s/commit/01e00a56f72f3c5592321da6cd5ef1d0540013aa))
* **k8s:** keep valid control-plane certificates on a delivery ([#206](https://github.com/chalkos-dev/chalkos-k8s/issues/206)) ([f6bfa7c](https://github.com/chalkos-dev/chalkos-k8s/commit/f6bfa7c8b4f40661ce801517a6a55d1a5b708e82))
* **k8s:** load changed Addon documents on a reload ([#196](https://github.com/chalkos-dev/chalkos-k8s/issues/196)) ([b42591c](https://github.com/chalkos-dev/chalkos-k8s/commit/b42591c6c661a14b2165b0db36e93ee7fb282414))
* **k8s:** protect the identity and trust flags of etcd, the controller-manager and the scheduler ([#201](https://github.com/chalkos-dev/chalkos-k8s/issues/201)) ([f02a090](https://github.com/chalkos-dev/chalkos-k8s/commit/f02a090ce5ff46b9df095ffbe5090781fe9c2ad1))
* **k8s:** refuse a CNI DaemonSet without its namespace ([#215](https://github.com/chalkos-dev/chalkos-k8s/issues/215)) ([8b8b77e](https://github.com/chalkos-dev/chalkos-k8s/commit/8b8b77e9df239323793daf0e94d80c692d771a1e))
* **k8s:** remove a node that never registered ([#199](https://github.com/chalkos-dev/chalkos-k8s/issues/199)) ([9b033b5](https://github.com/chalkos-dev/chalkos-k8s/commit/9b033b57c4bbf7de4438c75610e87ed7c6599c9e))
* **k8s:** resume node removal after a completed etcd leave ([#187](https://github.com/chalkos-dev/chalkos-k8s/issues/187)) ([1daba30](https://github.com/chalkos-dev/chalkos-k8s/commit/1daba30218c0620dc0f82918e80c59bbb8274cca))
* **k8s:** upgrade a node that is still cordoned first ([#209](https://github.com/chalkos-dev/chalkos-k8s/issues/209)) ([b131684](https://github.com/chalkos-dev/chalkos-k8s/commit/b1316847f29eff3688942cad62ad0b70591aebd9))
* **registry:** list digest-only repositories and report a stopped registry ([#200](https://github.com/chalkos-dev/chalkos-k8s/issues/200)) ([6b26121](https://github.com/chalkos-dev/chalkos-k8s/commit/6b26121bde1d98ee3824a3b8ce0071cb2fa9fa7d))
* **registry:** present the node's certificate to a Registry that asks for it ([#194](https://github.com/chalkos-dev/chalkos-k8s/issues/194)) ([72fed9c](https://github.com/chalkos-dev/chalkos-k8s/commit/72fed9cbc5ae6e1c4bdf7f74bc9b7a3b35628544)), closes [#182](https://github.com/chalkos-dev/chalkos-k8s/issues/182)
* **rotation:** replace the pods of an interrupted restart before reporting success ([#204](https://github.com/chalkos-dev/chalkos-k8s/issues/204)) ([e7d78bb](https://github.com/chalkos-dev/chalkos-k8s/commit/e7d78bb77aa815b3698ec3f2ed922a1bc5b4fda1))
* **vip:** release the VIPs on removal and end the stand-down of a called-off reboot ([#202](https://github.com/chalkos-dev/chalkos-k8s/issues/202)) ([4097ccc](https://github.com/chalkos-dev/chalkos-k8s/commit/4097ccc4cec1415f4135a7c0f1f7517e5c9d2065))


### Dependencies

* update chalkos to v0.41.0 ([#216](https://github.com/chalkos-dev/chalkos-k8s/issues/216)) ([8dd2a17](https://github.com/chalkos-dev/chalkos-k8s/commit/8dd2a17e93a857f963dc40c4b08cc61b7080c53e))
* update chalkos to v0.42.0 ([#223](https://github.com/chalkos-dev/chalkos-k8s/issues/223)) ([fe90c1c](https://github.com/chalkos-dev/chalkos-k8s/commit/fe90c1c2d00b41d944ff44eb54b51d2feab1321c))
* update chalkos-router to v0.18.2 ([#220](https://github.com/chalkos-dev/chalkos-k8s/issues/220)) ([c3187a3](https://github.com/chalkos-dev/chalkos-k8s/commit/c3187a3cbd67c850f071705123399205fa92f1ce))
* update chalkos-router to v0.18.3 ([#224](https://github.com/chalkos-dev/chalkos-k8s/issues/224)) ([6a74f62](https://github.com/chalkos-dev/chalkos-k8s/commit/6a74f62d155dca6d732759cd50bab2ab1a772871))

## [0.16.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.15.2...v0.16.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **release:** the published images need chalkctl v0.40.0 or later and chalkos-controller v0.9.1 or later. Older versions refuse them. Nodes need no upgrade first.

### Features

* **images:** build arm64 images and verify them in CI ([#156](https://github.com/chalkos-dev/chalkos-k8s/issues/156)) ([f370faa](https://github.com/chalkos-dev/chalkos-k8s/commit/f370faab83256e8d65dab4250ab904384106b8e7))
* **release:** publish the images for x86-64 and arm64 under one tag ([#160](https://github.com/chalkos-dev/chalkos-k8s/issues/160)) ([6585194](https://github.com/chalkos-dev/chalkos-k8s/commit/65851940f43643401bc3bc0768066b04f07babeb))


### Bug Fixes

* **ceph:** let ceph-volume run LVM on the host ([#179](https://github.com/chalkos-dev/chalkos-k8s/issues/179)) ([4c45f93](https://github.com/chalkos-dev/chalkos-k8s/commit/4c45f93fba5765e70f6053138c16908af4d67a1d))
* **nodeip:** discard interrupted network snapshots before selecting addresses ([#142](https://github.com/chalkos-dev/chalkos-k8s/issues/142)) ([8146e6a](https://github.com/chalkos-dev/chalkos-k8s/commit/8146e6acc32041d198b7940b8123e9d9ac662b17))
* **registry:** bound catalog scans and reject pagination loops ([#143](https://github.com/chalkos-dev/chalkos-k8s/issues/143)) ([5000d3d](https://github.com/chalkos-dev/chalkos-k8s/commit/5000d3dec9d557965fe235adf8b0e4c07b0b504a)), closes [#133](https://github.com/chalkos-dev/chalkos-k8s/issues/133)
* **registry:** close idle connections when each hook returns ([#145](https://github.com/chalkos-dev/chalkos-k8s/issues/145)) ([af830b8](https://github.com/chalkos-dev/chalkos-k8s/commit/af830b817081d9891a1957025d6ced01a48decfe)), closes [#134](https://github.com/chalkos-dev/chalkos-k8s/issues/134)
* **registry:** honor per-server CAs in containerd pulls ([#180](https://github.com/chalkos-dev/chalkos-k8s/issues/180)) ([0bc009f](https://github.com/chalkos-dev/chalkos-k8s/commit/0bc009ff84d806bf46addd310e417246050bfeb4))
* **rotation:** name pods that started while the new CA was accepted ([#158](https://github.com/chalkos-dev/chalkos-k8s/issues/158)) ([6c1744a](https://github.com/chalkos-dev/chalkos-k8s/commit/6c1744a9eec0ffc021d5dbc786ec298008f5c3cc))
* **rotation:** repeat a failed restart of the add-ons ([#155](https://github.com/chalkos-dev/chalkos-k8s/issues/155)) ([be74d0c](https://github.com/chalkos-dev/chalkos-k8s/commit/be74d0cf2a0f79776bbf19898a7154ded1a78fbf)), closes [#127](https://github.com/chalkos-dev/chalkos-k8s/issues/127)
* **rotation:** repeat a failed restart of the add-ons in the switch ([#177](https://github.com/chalkos-dev/chalkos-k8s/issues/177)) ([7b9a444](https://github.com/chalkos-dev/chalkos-k8s/commit/7b9a44482acb79beeed7a0d9dbd69d3d741fe27a)), closes [#175](https://github.com/chalkos-dev/chalkos-k8s/issues/175)
* **rotation:** wait until the static pods run on the new files ([#178](https://github.com/chalkos-dev/chalkos-k8s/issues/178)) ([7ac3464](https://github.com/chalkos-dev/chalkos-k8s/commit/7ac34642931440d83f0c1e5d1d33b210e7b95ed2)), closes [#176](https://github.com/chalkos-dev/chalkos-k8s/issues/176)


### Dependencies

* update chalkos to v0.38.0 ([#149](https://github.com/chalkos-dev/chalkos-k8s/issues/149)) ([ee050d7](https://github.com/chalkos-dev/chalkos-k8s/commit/ee050d79d411c1f4d8a8aca36e5c0872e3cacbb9))
* update chalkos to v0.39.0 ([#153](https://github.com/chalkos-dev/chalkos-k8s/issues/153)) ([6db4dc9](https://github.com/chalkos-dev/chalkos-k8s/commit/6db4dc90e7180f07c6efcf1ad0d5a78347bcc137))
* update chalkos to v0.40.0 ([#157](https://github.com/chalkos-dev/chalkos-k8s/issues/157)) ([5dcd822](https://github.com/chalkos-dev/chalkos-k8s/commit/5dcd8227992cf77fccfdd5d090ccb978fedaff98))
* update chalkos to v0.40.1 ([#161](https://github.com/chalkos-dev/chalkos-k8s/issues/161)) ([24bc529](https://github.com/chalkos-dev/chalkos-k8s/commit/24bc529782419b7c20d0c0715c054b2254c29cd1))
* update chalkos to v0.40.2 ([#163](https://github.com/chalkos-dev/chalkos-k8s/issues/163)) ([8a55965](https://github.com/chalkos-dev/chalkos-k8s/commit/8a55965bbcc965a25b45dca7be9717bd4252f2c3))
* update chalkos to v0.40.3 ([#181](https://github.com/chalkos-dev/chalkos-k8s/issues/181)) ([4a62923](https://github.com/chalkos-dev/chalkos-k8s/commit/4a6292380d1776b82c4c81b93810aa1558806cef))
* update chalkos-router to v0.18.0 ([#162](https://github.com/chalkos-dev/chalkos-k8s/issues/162)) ([626428e](https://github.com/chalkos-dev/chalkos-k8s/commit/626428ea40acbbb913a49d11bcf8789da478ea85))
* update chalkos-router to v0.18.1 ([#186](https://github.com/chalkos-dev/chalkos-k8s/issues/186)) ([4ec9bd1](https://github.com/chalkos-dev/chalkos-k8s/commit/4ec9bd1f46558d55e9b19d7361eb163edeea19fb))

## [0.15.2](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.15.1...v0.15.2) (2026-12-14)


### Bug Fixes

* **vip:** hand off the VIPs only once they are removed ([#138](https://github.com/chalkos-dev/chalkos-k8s/issues/138)) ([e2320c3](https://github.com/chalkos-dev/chalkos-k8s/commit/e2320c32cff3823477810a8b0f244a5b3eb1d015))


### Dependencies

* update chalkos to v0.37.0 ([#140](https://github.com/chalkos-dev/chalkos-k8s/issues/140)) ([cfcf255](https://github.com/chalkos-dev/chalkos-k8s/commit/cfcf2550132f73405bf1a9cf439d165cb682dfa3))
* update chalkos-router to v0.17.2 ([#141](https://github.com/chalkos-dev/chalkos-k8s/issues/141)) ([e6b6017](https://github.com/chalkos-dev/chalkos-k8s/commit/e6b601749064dd6495896d5232303b68a61ef6e0))

## [0.15.1](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.15.0...v0.15.1) (2026-12-13)


### Bug Fixes

* **node:** refuse labels and taints the kubelet does not parse ([#128](https://github.com/chalkos-dev/chalkos-k8s/issues/128)) ([dd62c42](https://github.com/chalkos-dev/chalkos-k8s/commit/dd62c42b6f6b931944c97e5d815cd6a234a0383b))
* **rotation:** restart the add-ons in the last control plane's turn of a CA rotation ([#125](https://github.com/chalkos-dev/chalkos-k8s/issues/125)) ([a875d3e](https://github.com/chalkos-dev/chalkos-k8s/commit/a875d3e28cc0e08afc221231e0348ab201b3a759))


### Dependencies

* update chalkos to v0.36.1 ([#130](https://github.com/chalkos-dev/chalkos-k8s/issues/130)) ([b8f8530](https://github.com/chalkos-dev/chalkos-k8s/commit/b8f853072670c0a2f0d431bea4af84a2b3a4b9e7))
* update chalkos-router to v0.17.1 ([#137](https://github.com/chalkos-dev/chalkos-k8s/issues/137)) ([59189c4](https://github.com/chalkos-dev/chalkos-k8s/commit/59189c4d6c9abf5d8c4efda1f9b3ec2c90b4f600))

## [0.15.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.14.3...v0.15.0) (2026-12-13)


### Features

* run Kubernetes nodes as containers on chalkos's container platform ([#108](https://github.com/chalkos-dev/chalkos-k8s/issues/108)) ([432409c](https://github.com/chalkos-dev/chalkos-k8s/commit/432409c6f4acb15e7c7d2f618580348683a2c6a0))


### Dependencies

* update chalkos to v0.36.0 ([#109](https://github.com/chalkos-dev/chalkos-k8s/issues/109)) ([68966f1](https://github.com/chalkos-dev/chalkos-k8s/commit/68966f1ec59d737de97b46246d0f4b0362729ca5))
* update chalkos-router to v0.17.0 ([#112](https://github.com/chalkos-dev/chalkos-k8s/issues/112)) ([bfc269b](https://github.com/chalkos-dev/chalkos-k8s/commit/bfc269bd709c58606b0644b30b969be08c6bfac5))

## [0.14.3](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.14.2...v0.14.3) (2026-12-12)


### Dependencies

* update chalkos to v0.35.0 ([#106](https://github.com/chalkos-dev/chalkos-k8s/issues/106)) ([16031dc](https://github.com/chalkos-dev/chalkos-k8s/commit/16031dcf213952d431c387d2f55cf9efae0513e3))
* update chalkos-router to v0.14.0 ([#102](https://github.com/chalkos-dev/chalkos-k8s/issues/102)) ([2428e44](https://github.com/chalkos-dev/chalkos-k8s/commit/2428e44e49af2a95dbebbda164b14612e9884d6a))
* update chalkos-router to v0.15.0 ([#105](https://github.com/chalkos-dev/chalkos-k8s/issues/105)) ([6a911fc](https://github.com/chalkos-dev/chalkos-k8s/commit/6a911fc2ee7dbb46bb876ff48cdd51a978fc25b3))
* update chalkos-router to v0.16.0 ([#107](https://github.com/chalkos-dev/chalkos-k8s/issues/107)) ([5d824e3](https://github.com/chalkos-dev/chalkos-k8s/commit/5d824e3e7d63127e95c93be6c345dc979e30e560))

## [0.14.2](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.14.1...v0.14.2) (2026-12-12)


### Dependencies

* update chalkos-router to v0.13.0 ([#100](https://github.com/chalkos-dev/chalkos-k8s/issues/100)) ([edf2d41](https://github.com/chalkos-dev/chalkos-k8s/commit/edf2d41d10ccb8d7c102811114572672ff520e28))

## [0.14.1](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.14.0...v0.14.1) (2026-12-11)


### Dependencies

* update chalkos to v0.34.0 ([#98](https://github.com/chalkos-dev/chalkos-k8s/issues/98)) ([0854dea](https://github.com/chalkos-dev/chalkos-k8s/commit/0854dea5030abf4d516f610fab01f913179762bc))

## [0.14.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.13.2...v0.14.0) (2026-12-11)


### Features

* **rollout:** hold etcd's restart reservation while a control plane reboots ([#94](https://github.com/chalkos-dev/chalkos-k8s/issues/94)) ([87de24d](https://github.com/chalkos-dev/chalkos-k8s/commit/87de24d38af7e2d0acd07bfebe3b3912d0649790))


### Bug Fixes

* **agent:** hold etcd restarts back on an unknown reservation ([#93](https://github.com/chalkos-dev/chalkos-k8s/issues/93)) ([43d6c33](https://github.com/chalkos-dev/chalkos-k8s/commit/43d6c33b4c1b775b3df2c7be5469e5b55aa9e8f1))
* **agent:** keep etcd's quorum when renewing control-plane certificates ([#91](https://github.com/chalkos-dev/chalkos-k8s/issues/91)) ([a072c5b](https://github.com/chalkos-dev/chalkos-k8s/commit/a072c5b687911aa88a1c19bee76c8ea928807963))


### Dependencies

* update chalkos to v0.33.1 ([#96](https://github.com/chalkos-dev/chalkos-k8s/issues/96)) ([8c6b87a](https://github.com/chalkos-dev/chalkos-k8s/commit/8c6b87aeaf135803a425a68ddbdb7fc26a1712bd))
* update chalkos-router to v0.12.1 ([#97](https://github.com/chalkos-dev/chalkos-k8s/issues/97)) ([8291775](https://github.com/chalkos-dev/chalkos-k8s/commit/829177554611385b60b57d983dbd4b15e51bc538))

## [0.13.2](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.13.1...v0.13.2) (2026-12-11)


### Dependencies

* update chalkos to v0.33.0 ([#85](https://github.com/chalkos-dev/chalkos-k8s/issues/85)) ([be98169](https://github.com/chalkos-dev/chalkos-k8s/commit/be981692d4e196c8ce374d2b1b46ac7e0c30fdf1))
* update chalkos-router to v0.12.0 ([#89](https://github.com/chalkos-dev/chalkos-k8s/issues/89)) ([e2427e5](https://github.com/chalkos-dev/chalkos-k8s/commit/e2427e57c5264d7852749aa84a37245d85069011))

## [0.13.1](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.13.0...v0.13.1) (2026-12-11)


### Dependencies

* update chalkos to v0.32.1 ([#82](https://github.com/chalkos-dev/chalkos-k8s/issues/82)) ([80ccb1d](https://github.com/chalkos-dev/chalkos-k8s/commit/80ccb1d71852be8aac09feb7b604bc38c021315e))

## [0.13.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.12.3...v0.13.0) (2026-12-10)


### Features

* **status:** warn when a control plane reaches its peers from another address ([#74](https://github.com/chalkos-dev/chalkos-k8s/issues/74)) ([1c3a2a9](https://github.com/chalkos-dev/chalkos-k8s/commit/1c3a2a930f0bb30ef98c424a146eca0558f61c7a))

## [0.12.3](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.12.2...v0.12.3) (2026-12-10)


### Bug Fixes

* let the home lab's nodes join through the router ([#70](https://github.com/chalkos-dev/chalkos-k8s/issues/70)) ([b1ec190](https://github.com/chalkos-dev/chalkos-k8s/commit/b1ec1907947b11b2a427293c0a1e28cdd2615603))


### Dependencies

* update chalkos to v0.32.0 ([#71](https://github.com/chalkos-dev/chalkos-k8s/issues/71)) ([3d6b053](https://github.com/chalkos-dev/chalkos-k8s/commit/3d6b053115eb7c86980fff56acdab3d84c591709))

## [0.12.2](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.12.1...v0.12.2) (2026-12-10)


### Dependencies

* update chalkos to v0.31.1 ([#68](https://github.com/chalkos-dev/chalkos-k8s/issues/68)) ([a18aa45](https://github.com/chalkos-dev/chalkos-k8s/commit/a18aa459a7a3e7749ea820034a534ed692e4f3cd))

## [0.12.1](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.12.0...v0.12.1) (2026-12-10)


### Dependencies

* update chalkos to v0.31.0 ([#65](https://github.com/chalkos-dev/chalkos-k8s/issues/65)) ([5ef7c9c](https://github.com/chalkos-dev/chalkos-k8s/commit/5ef7c9cd2cfc0675f5287b6a4528b9b3c249d3f8))

## [0.12.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.11.0...v0.12.0) (2026-12-10)


### Features

* **registry:** let nodes of other clusters read from the cluster registry ([#61](https://github.com/chalkos-dev/chalkos-k8s/issues/61)) ([483d5e4](https://github.com/chalkos-dev/chalkos-k8s/commit/483d5e4a79ef1b67b1a6b74e73641160d8304e82))
* **registry:** serve chalkos OS images from the cluster registry ([#63](https://github.com/chalkos-dev/chalkos-k8s/issues/63)) ([8decfeb](https://github.com/chalkos-dev/chalkos-k8s/commit/8decfebd8f2f8a12052e160a68cbffd72c7d4cd8))


### Dependencies

* update chalkos to v0.30.0 ([#64](https://github.com/chalkos-dev/chalkos-k8s/issues/64)) ([35da0eb](https://github.com/chalkos-dev/chalkos-k8s/commit/35da0ebdea087a4c8d33252e76800c39b154f9be))

## [0.11.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.10.0...v0.11.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* remove the Cluster API guide and fix stale facts ([#57](https://github.com/chalkos-dev/chalkos-k8s/issues/57))

### Documentation

* remove the Cluster API guide and fix stale facts ([#57](https://github.com/chalkos-dev/chalkos-k8s/issues/57)) ([385950e](https://github.com/chalkos-dev/chalkos-k8s/commit/385950ee17bbc61e96beea9850ddcf3162320069))

## [0.10.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.9.0...v0.10.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* follow chalkos 0.27 and chalkos-router 0.10 ([#51](https://github.com/chalkos-dev/chalkos-k8s/issues/51))

### Features

* follow chalkos 0.27 and chalkos-router 0.10 ([#51](https://github.com/chalkos-dev/chalkos-k8s/issues/51)) ([99bc8be](https://github.com/chalkos-dev/chalkos-k8s/commit/99bc8beec690956d5d1ce2c999e8e7249ad0b3c1))

## [0.9.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.8.0...v0.9.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* **homelab:** vm.sh at the top of the example and one cluster file with an air-gap toggle ([#49](https://github.com/chalkos-dev/chalkos-k8s/issues/49))

### Documentation

* **homelab:** vm.sh at the top of the example and one cluster file with an air-gap toggle ([#49](https://github.com/chalkos-dev/chalkos-k8s/issues/49)) ([ebc709e](https://github.com/chalkos-dev/chalkos-k8s/commit/ebc709e49f285057a701a9672643ed2bfa455dd1))

## [0.8.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.7.0...v0.8.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* the images need chalkos v0.26.0 clusters: secrets files of version 5 of one cluster each, and a Bootstrap CA in place of the OS CA.

### Features

* follow chalkos 0.26 and rotate without pauses ([#47](https://github.com/chalkos-dev/chalkos-k8s/issues/47)) ([108dd9e](https://github.com/chalkos-dev/chalkos-k8s/commit/108dd9efb9154584abe05a3410f1633a0a6798e4))

## [0.7.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.6.0...v0.7.0) (2026-12-07)


### ⚠ BREAKING CHANGES

* follow chalkos v0.21.0 MachinePool ([#45](https://github.com/chalkos-dev/chalkos-k8s/issues/45))

### Features

* follow chalkos v0.21.0 MachinePool ([#45](https://github.com/chalkos-dev/chalkos-k8s/issues/45)) ([c1ff6ee](https://github.com/chalkos-dev/chalkos-k8s/commit/c1ff6ee32a22330c86db5068e9ced6eac00f32cb))

## [0.6.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.5.0...v0.6.0) (2026-12-07)


### Features

* BGP ([#33](https://github.com/chalkos-dev/chalkos-k8s/issues/33)) ([c53643f](https://github.com/chalkos-dev/chalkos-k8s/commit/c53643f7fb4a6bd1508c8087f6e7733e50106d99))
* renewals, removal and revocation ([#26](https://github.com/chalkos-dev/chalkos-k8s/issues/26)) ([fa8c08c](https://github.com/chalkos-dev/chalkos-k8s/commit/fa8c08c635d22e011b2c104969af13eb493f2f58))
* rotations ([#28](https://github.com/chalkos-dev/chalkos-k8s/issues/28)) ([85c23b1](https://github.com/chalkos-dev/chalkos-k8s/commit/85c23b1148dcd0f4d79a81896c079b719604b362))
* templates and examples ([#39](https://github.com/chalkos-dev/chalkos-k8s/issues/39)) ([fd86ed0](https://github.com/chalkos-dev/chalkos-k8s/commit/fd86ed0c23d79ba8f2ff1c8f4f236cb2c0a8060f))
* the cluster registry ([#29](https://github.com/chalkos-dev/chalkos-k8s/issues/29)) ([e40cdcd](https://github.com/chalkos-dev/chalkos-k8s/commit/e40cdcdd0e7175d4db3197403b8c3a82a4d6a32b))
* the cluster registry's operations ([#30](https://github.com/chalkos-dev/chalkos-k8s/issues/30)) ([1be5e4f](https://github.com/chalkos-dev/chalkos-k8s/commit/1be5e4f71917723a00527a90f09150a9a2081e77))

## [0.5.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.4.0...v0.5.0) (2026-12-07)


### Features

* allow a downgrade that undoes an upgrade ([#23](https://github.com/chalkos-dev/chalkos-k8s/issues/23)) ([c9c6758](https://github.com/chalkos-dev/chalkos-k8s/commit/c9c6758de2f206c4a49ae3ddb72bcbf7b43bd5d6))
* the kubeconfig operation ([#22](https://github.com/chalkos-dev/chalkos-k8s/issues/22)) ([dab92e6](https://github.com/chalkos-dev/chalkos-k8s/commit/dab92e620104d5aa90a482296c89c1ab37ba4ead))


### Bug Fixes

* bootstrap answers once the control plane serves ([#24](https://github.com/chalkos-dev/chalkos-k8s/issues/24)) ([914f5d7](https://github.com/chalkos-dev/chalkos-k8s/commit/914f5d75d1bce1950fb51529c04720b850641f00))

## [0.4.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.3.0...v0.4.0) (2026-12-07)


### Features

* status and etcd operations ([#18](https://github.com/chalkos-dev/chalkos-k8s/issues/18)) ([5709bd9](https://github.com/chalkos-dev/chalkos-k8s/commit/5709bd944e816fe418b5fc3d60a712cc4a5b63e3))
* the rollout ([#20](https://github.com/chalkos-dev/chalkos-k8s/issues/20)) ([e87758b](https://github.com/chalkos-dev/chalkos-k8s/commit/e87758b4f2a00a01d7d34342074f46e3a053fc29))
* the rollout's hooks ([#19](https://github.com/chalkos-dev/chalkos-k8s/issues/19)) ([4e7bc75](https://github.com/chalkos-dev/chalkos-k8s/commit/4e7bc75315b3e525f7d19d572b89938b20048d45))

## [0.3.0](https://github.com/chalkos-dev/chalkos-k8s/compare/v0.2.0...v0.3.0) (2026-12-07)


### ⚠ BREAKING CHANGES

* rename chalk8s to chalkos-k8s ([#17](https://github.com/chalkos-dev/chalkos-k8s/issues/17))

### Features

* bring-up ([#15](https://github.com/chalkos-dev/chalkos-k8s/issues/15)) ([6a7dd87](https://github.com/chalkos-dev/chalkos-k8s/commit/6a7dd87dde6ac96a7e6203afa8ac9730150555b1))
* the agent ([#12](https://github.com/chalkos-dev/chalkos-k8s/issues/12)) ([f425343](https://github.com/chalkos-dev/chalkos-k8s/commit/f4253432043fc8a637c247c13cbf6caa3f600de4))
* the delivery check ([#13](https://github.com/chalkos-dev/chalkos-k8s/issues/13)) ([e0a9832](https://github.com/chalkos-dev/chalkos-k8s/commit/e0a983293929c5f59bc13624ba4ad12667fe6cc8))


### Code Refactoring

* rename chalk8s to chalkos-k8s ([#17](https://github.com/chalkos-dev/chalkos-k8s/issues/17)) ([c97babb](https://github.com/chalkos-dev/chalkos-k8s/commit/c97babb3eb9b4ca40be016d544cefc2bce4a9348))

## [0.2.0](https://github.com/chalkos-dev/chalk8s/compare/v0.1.0...v0.2.0) (2026-12-07)


### Features

* containerd, the CNI and the registries ([#9](https://github.com/chalkos-dev/chalk8s/issues/9)) ([b9de9f8](https://github.com/chalkos-dev/chalk8s/commit/b9de9f8ef4d5e58c6cc56593c34e95522d0c86ef))
* prepare the node and run the kubelet ([#8](https://github.com/chalkos-dev/chalk8s/issues/8)) ([abe3872](https://github.com/chalkos-dev/chalk8s/commit/abe387257ec4fc8ea15f62384bbe8ea681225e66))
* storage and GPU features ([#6](https://github.com/chalkos-dev/chalk8s/issues/6)) ([093f2cc](https://github.com/chalkos-dev/chalk8s/commit/093f2cce82fdd01523375495d909c529b46ae541))
* the cluster model and its output ([#4](https://github.com/chalkos-dev/chalk8s/issues/4)) ([b1b27be](https://github.com/chalkos-dev/chalk8s/commit/b1b27beea466c7b53454194a556dc98b52dbe4b7))

## 0.1.0 (2026-12-07)


### Features

* keep the kinds' settings once a node holds Kubernetes materials ([904abba](https://github.com/chalkos-dev/chalk8s/commit/904abba6bb64e4326104a9228e08ee9b659033d5))
* kind rules on the materials fact ([#2](https://github.com/chalkos-dev/chalk8s/issues/2)) ([904abba](https://github.com/chalkos-dev/chalk8s/commit/904abba6bb64e4326104a9228e08ee9b659033d5))
