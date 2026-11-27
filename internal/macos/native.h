#ifndef SHAREPORT_MACOS_NATIVE_H
#define SHAREPORT_MACOS_NATIVE_H
#include <stdint.h>

void SPRunGUI(int background);
void SPStopGUI(void);
int SPStartTray(const void *icon, int length, uintptr_t callback);
void SPStopTray(void);
int SPOpenBrowser(const char *address);
void SPNotice(const char *message);
char *SPBundlePath(void);
char *SPRuntimeDirectory(void);
char *SPChoosePaths(const char *title, int folder, int multiple);
int SPStartupStatus(void);
int SPSetStartup(int enabled);
int SPKeychainKey(unsigned char *key, const unsigned char *candidate, int create);
int SPVolumeID(int fd, unsigned char *uuid);
void *SPWatchTree(const char *path, uintptr_t callback);
void SPStopWatch(void *watch);

#endif
