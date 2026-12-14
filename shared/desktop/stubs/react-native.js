// Desktop's `react-native`: react-native-web, plus the mobile-only names shared code imports and
// only touches behind isMobile/isIOS. react-native-web is ESM only, and rolldown fails the build
// on an import that names something the module does not export.
export * from 'react-native-web'
export const ActionSheetIOS = undefined
export const DynamicColorIOS = undefined
export const PermissionsAndroid = undefined
